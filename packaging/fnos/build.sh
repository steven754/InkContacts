#!/bin/bash
# 构建飞牛 fnOS FPK 安装包（x86 / arm 各一个）。
# 用法：packaging/fnos/build.sh
#   默认未签名（--nosign，仅供手动安装测试），产物 InkContacts-<版本>-<架构>.fpk
#   签名构建（上传开发者中心）：FNPACK_KEY=/path/developer.key FNPACK_CRT=/path/developer.crt packaging/fnos/build.sh
#   签名产物 InkContacts-<版本>-<架构>-signed.fpk。证书/私钥只经环境变量传入，切勿提交进仓库。
# 依赖：Go 工具链（GO 环境变量可指定）、curl（首次下载 fnpack 时）
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
PKG_DIR="$ROOT/packaging/fnos"
DIST="$ROOT/dist"
VERSION="$(grep -E '^version' "$PKG_DIR/manifest" | sed -E 's/.*=[[:space:]]*//' | tr -d '[:space:]')"
GO="${GO:-go}"
FNPACK="${FNPACK:-}"

# fnpack：优先用环境变量/PATH，否则下载到缓存目录
if [ -z "$FNPACK" ]; then
    if command -v fnpack >/dev/null 2>&1; then
        FNPACK="$(command -v fnpack)"
    else
        CACHE="${XDG_CACHE_HOME:-$HOME/.cache}/inkcontacts"
        mkdir -p "$CACHE"
        FNPACK="$CACHE/fnpack"
        if [ ! -x "$FNPACK" ]; then
            echo "下载 fnpack ..."
            curl -fsSL -o "$FNPACK" https://static2.fnnas.com/fnpack/fnpack-1.3.4-linux-amd64
            chmod +x "$FNPACK"
        fi
    fi
fi

# 图标 PNG 是生成物、不进仓库；干净检出（如 GitHub Actions）里没有，先生成
if [ ! -f "$PKG_DIR/ICON.PNG" ] || [ ! -f "$PKG_DIR/ICON_256.PNG" ] || [ ! -f "$PKG_DIR/app/ui/images/icon_256.png" ]; then
    echo "生成图标 ..."
    python3 "$PKG_DIR/make_icon.py"
fi

mkdir -p "$DIST"
rm -rf "$DIST/build-x86" "$DIST/build-arm"

build_one() {
    local platform="$1" goarch="$2"
    local stage="$DIST/build-$platform"
    echo "== 构建 $platform (linux/$goarch) =="
    mkdir -p "$stage"
    # 组装包目录（排除构建脚本本身与 .gitkeep）
    cp "$PKG_DIR/manifest" "$PKG_DIR/ICON.PNG" "$PKG_DIR/ICON_256.PNG" "$stage/"
    cp -r "$PKG_DIR/cmd" "$PKG_DIR/config" "$PKG_DIR/wizard" "$PKG_DIR/app" "$stage/"
    rm -f "$stage/wizard/.gitkeep"
    sed -i -E "s/^platform[[:space:]]*=.*/platform              = $platform/" "$stage/manifest"
    chmod +x "$stage/cmd/"*
    # 交叉编译二进制放进 app/
    (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$goarch" "$GO" build -trimpath -ldflags='-s -w' -o "$stage/app/inkcontacts" ./cmd/inkcontacts)
    chmod +x "$stage/app/inkcontacts"
    # fnpack 输出 <appname>.fpk 到当前目录
    # 传了 FNPACK_KEY/FNPACK_CRT 则签名构建，否则未签名
    local suffix=""
    if [ -n "${FNPACK_KEY:-}" ] && [ -n "${FNPACK_CRT:-}" ]; then
        (cd "$DIST" && "$FNPACK" build --key "$FNPACK_KEY" --cert "$FNPACK_CRT" -d "$stage")
        suffix="-signed"
    else
        (cd "$DIST" && "$FNPACK" build --nosign -d "$stage")
    fi
    mv "$DIST/inkcontacts.fpk" "$DIST/InkContacts-$VERSION-$platform$suffix.fpk"
    echo "生成 $DIST/InkContacts-$VERSION-$platform$suffix.fpk"
}

build_one x86 amd64
build_one arm arm64

echo "完成："
ls -lh "$DIST"/*.fpk
