package main

import (
	"net"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestResolveListenDefaultIPv4Only(t *testing.T) {
	for _, addr := range []string{":38471", "0.0.0.0:38471", "[::]:38471"} {
		network, listenAddr := resolveListen(addr, false)
		if network != "tcp4" || listenAddr != "0.0.0.0:38471" {
			t.Fatalf("resolveListen(%q,false)=%s %s, want tcp4 0.0.0.0:38471", addr, network, listenAddr)
		}
	}
}

func TestResolveListenIPv6DualStack(t *testing.T) {
	network, listenAddr := resolveListen(":38471", true)
	if network != "tcp" || listenAddr != "[::]:38471" {
		t.Fatalf("resolveListen(:38471,true)=%s %s, want tcp [::]:38471", network, listenAddr)
	}
}

func TestListenIPv4OnlyByDefault(t *testing.T) {
	network, listenAddr := resolveListen(":0", parseBool(""))
	ln, err := net.Listen(network, listenAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if ip := ln.Addr().(*net.TCPAddr).IP; ip.To4() == nil {
		t.Fatalf("default listen addr %v is not IPv4", ln.Addr())
	}
}

func TestListenIPv6WhenEnabled(t *testing.T) {
	network, listenAddr := resolveListen(":0", parseBool("true"))
	ln, err := net.Listen(network, listenAddr)
	if err != nil {
		t.Skipf("IPv6 unavailable in this environment: %v", err)
	}
	defer ln.Close()
	if ip := ln.Addr().(*net.TCPAddr).IP; ip.To4() != nil {
		t.Fatalf("IPv6-enabled listen addr %v is IPv4-only", ln.Addr())
	}
}

func TestParseBool(t *testing.T) {
	for _, v := range []string{"true", "TRUE", "1", "yes", "on", " true "} {
		if !parseBool(v) {
			t.Fatalf("parseBool(%q)=false", v)
		}
	}
	for _, v := range []string{"", "false", "0", "no", "off", "anything"} {
		if parseBool(v) {
			t.Fatalf("parseBool(%q)=true", v)
		}
	}
}

// build.sh 从 manifest 取版本，检查唯一的三段式版本声明。
func TestPackagingVersion(t *testing.T) {
	manifest, err := os.ReadFile("../../packaging/fnos/manifest")
	if err != nil {
		t.Fatal(err)
	}
	versions := regexp.MustCompile(`(?m)^version[ \t]*=[ \t]*(.*)$`).FindAllSubmatch(manifest, -1)
	if len(versions) != 1 || !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`).Match(versions[0][1]) {
		t.Fatal("manifest must have exactly one version in x.y.z format")
	}
}

// TestPackagingManifestAndWizard 校验审核两项在打包文件中的声明。
func TestPackagingManifestAndWizard(t *testing.T) {
	manifest, err := os.ReadFile("../../packaging/fnos/manifest")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(manifest), "os_min_version        = 1.1.3100") {
		t.Fatal("manifest missing os_min_version = 1.1.3100")
	}
	for _, f := range []string{"../../packaging/fnos/wizard/install", "../../packaging/fnos/wizard/config"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		for _, want := range []string{`"type": "switch"`, `"field": "wizard_ipv6"`, "公网 IPv6"} {
			if !strings.Contains(s, want) {
				t.Fatalf("%s missing %s", f, want)
			}
		}
		// 字符串 initValue "false" 在向导前端是真值，开关会渲染为开；默认关必须省略该字段。
		if strings.Contains(s, `"initValue": "false"`) {
			t.Fatalf("%s switch initValue \"false\" renders ON in wizard; omit it", f)
		}
	}
	for _, f := range []string{"../../packaging/fnos/cmd/install_callback", "../../packaging/fnos/cmd/config_callback", "../../packaging/fnos/cmd/main"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "ipv6.conf") {
			t.Fatalf("%s missing ipv6.conf handling", f)
		}
	}
}
