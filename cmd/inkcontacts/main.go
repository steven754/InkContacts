// 墨联 InkContacts：飞牛 NAS 自托管通讯录同步服务。
//
// 双监听：
//   - TCP 端口（INK_ADDR）：CardDAV 同步 + 直连网页，Basic Auth 设备密码；
//     不信任 X-Trim-* 身份头（TCP 上可伪造）。
//   - Unix Socket（INK_SOCKET，可选）：飞牛统一网关入口，网关校验飞牛登录态
//     后同源反代（解决 HTTPS 域名下 iframe 混合内容白屏），注入可信身份头
//     X-Trim-Userid/Isadmin/Username，网页免输密码。路径带 /app/inkcontacts 前缀。
//
// 环境变量：
//
//	INK_ADDR  TCP 监听地址，默认 :8080
//	INK_DATA  数据目录，默认 ./data
//	INK_SOCKET  网关 Unix Socket 路径（可选，如 ${TRIM_APPDEST}/app.sock）
//	INK_GATEWAY_PREFIX  网关路径前缀，默认 /app/inkcontacts
//	INK_INITIAL_PASSWORD_FILE  安装向导 admin 初始密码文件（仅首次生效，用后删除）
//	INK_RESET_PASSWORD_FILE  应用设置重置 admin 密码文件（强制生效，用后删除）
//	INK_PORT  CardDAV 端口（同步设置页展示用，默认从 INK_ADDR 推导）
//	INK_IPV6  是否开启 IPv6 双栈监听（true/1/yes/on 开启；默认关闭，仅 IPv4）
package main

import (
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/steven754/InkContacts/internal/auth"
	"github.com/steven754/InkContacts/internal/carddav"
	"github.com/steven754/InkContacts/internal/store"
	"github.com/steven754/InkContacts/internal/web"
)

func main() {
	addr := envOr("INK_ADDR", ":8080")
	dataDir := envOr("INK_DATA", "./data")
	socketPath := os.Getenv("INK_SOCKET")
	gatewayPrefix := envOr("INK_GATEWAY_PREFIX", "/app/inkcontacts")

	st, err := store.New(dataDir)
	if err != nil {
		log.Fatalf("初始化存储失败: %v", err)
	}
	au, err := auth.LoadWithPasswordFiles(dataDir,
		envOr("INK_INITIAL_PASSWORD_FILE", dataDir+"/initial_admin_password"),
		envOr("INK_RESET_PASSWORD_FILE", dataDir+"/reset_admin_password"))
	if err != nil {
		log.Fatalf("加载用户表失败: %v", err)
	}
	// 每日维护：自动快照（保留 7 天）+ 回收站 30 天过期清理，启动时跑一次后每小时检查。
	maintain := func() {
		for _, user := range st.UserDirs() {
			if _, err := st.EnsureDailySnapshot(user, 7); err != nil {
				log.Printf("每日快照失败 user=%s: %v", user, err)
			}
			if n, err := st.CleanupTrash(user, 30*24*time.Hour); err == nil && n > 0 {
				log.Printf("回收站过期清理 user=%s 删除 %d 条", user, n)
			}
		}
	}
	maintain()
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			maintain()
		}
	}()

	dav := &carddav.Handler{Store: st, Auth: au}
	webHandler, err := web.New(st, au)
	if err != nil {
		log.Fatalf("初始化网页界面失败: %v", err)
	}
	webHandler.Sync = dav
	webHandler.IPv6 = parseBool(os.Getenv("INK_IPV6"))
	webHandler.Port = os.Getenv("INK_PORT")
	if webHandler.Port == "" {
		if _, port, err := net.SplitHostPort(addr); err == nil {
			webHandler.Port = port
		}
	}

	// TCP 入口：CardDAV + 直连网页
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/carddav", dav.WellKnown)
	mux.Handle("/dav/", dav)
	mux.Handle("/dav", dav)
	webHandler.Register(mux)

	network, listenAddr := resolveListen(addr, webHandler.IPv6)
	tcpLn, err := net.Listen(network, listenAddr)
	if err != nil {
		log.Fatalf("监听 %s %s 失败: %v", network, listenAddr, err)
	}
	log.Printf("墨联 InkContacts 启动，TCP 监听 %s %s（IPv6 双栈=%v），数据目录 %s", network, tcpLn.Addr(), webHandler.IPv6, dataDir)
	errCh := make(chan error, 2)
	go func() { errCh <- http.Serve(tcpLn, mux) }()

	// 网关入口：仅网页路由，剥掉 /app/inkcontacts 前缀，信任网关身份头
	if socketPath != "" {
		_ = os.Remove(socketPath) // 清理残留 socket
		unixLn, err := net.Listen("unix", socketPath)
		if err != nil {
			log.Fatalf("监听 Unix Socket %s 失败: %v", socketPath, err)
		}
		_ = os.Chmod(socketPath, 0o666) // 网关进程用户未知，确保可连接
		gwMux := http.NewServeMux()
		webHandler.Register(gwMux, gatewayPrefix) // 带前缀注册，不剥路径
		handler := au.GatewayMiddleware(gwMux)
		log.Printf("飞牛统一网关入口：Unix Socket %s，前缀 %s", socketPath, gatewayPrefix)
		go func() { errCh <- http.Serve(unixLn, handler) }()
	}

	log.Fatal(<-errCh)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// parseBool 解析开关型环境变量（向导 switch 值经脚本归一化后传入）。
func parseBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "yes", "on":
		return true
	}
	return false
}

// resolveListen 按 IPv6 开关决定监听网络与地址。
// 默认（IPv6 关闭）：tcp4 + 0.0.0.0，不监听 IPv6，避免公网 IPv6 暴露（审核要求）。
// 开启：tcp + [::] 双栈。INK_ADDR 显式指定具体主机时尊重该主机，
// 但关闭状态下通配地址（空/0.0.0.0/[::]）一律收敛为 IPv4 通配。
func resolveListen(addr string, ipv6 bool) (network, listenAddr string) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		// 无法解析时按原样交给 net.Listen 报错；关闭状态仍限定 tcp4。
		if ipv6 {
			return "tcp", addr
		}
		return "tcp4", addr
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		if ipv6 {
			return "tcp", net.JoinHostPort("::", port)
		}
		return "tcp4", net.JoinHostPort("0.0.0.0", port)
	default:
		if ip := net.ParseIP(host); ip != nil && ip.To4() != nil {
			return "tcp4", addr
		}
		return "tcp", addr
	}
}
