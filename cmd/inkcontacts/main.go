// 墨联 InkContacts：飞牛 NAS 自托管通讯录同步服务（一期骨架）。
//
// 环境变量：
//
//	INK_ADDR  监听地址，默认 :8080
//	INK_DATA  数据目录，默认 ./data
//	INK_INITIAL_PASSWORD_FILE  安装向导写入的 admin 初始密码明文文件（可选，用后删除）
package main

import (
	"log"
	"net/http"
	"os"

	"github.com/steven754/InkContacts/internal/auth"
	"github.com/steven754/InkContacts/internal/carddav"
	"github.com/steven754/InkContacts/internal/store"
	"github.com/steven754/InkContacts/internal/web"
)

func main() {
	addr := envOr("INK_ADDR", ":8080")
	dataDir := envOr("INK_DATA", "./data")

	st, err := store.New(dataDir)
	if err != nil {
		log.Fatalf("初始化存储失败: %v", err)
	}
	au, err := auth.LoadWithInitialPassword(dataDir, envOr("INK_INITIAL_PASSWORD_FILE", dataDir+"/initial_admin_password"))
	if err != nil {
		log.Fatalf("加载用户表失败: %v", err)
	}
	dav := &carddav.Handler{Store: st, Auth: au}
	webHandler, err := web.New(st, au)
	if err != nil {
		log.Fatalf("初始化网页界面失败: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/carddav", dav.WellKnown)
	mux.Handle("/dav/", dav)
	mux.Handle("/dav", dav)
	webHandler.Register(mux)

	log.Printf("墨联 InkContacts 启动，监听 %s，数据目录 %s", addr, dataDir)
	log.Fatal(http.ListenAndServe(addr, mux))
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
