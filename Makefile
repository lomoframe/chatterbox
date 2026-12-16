# chatterbox — Steam Frame VR AI 伴侣
# 约定参照 govr/zuma。当前桩为纯 Go;Phase 0 引入 cgo Vulkan 捕获后,
# frame 交叉编译需接 sysroot 环境(参照 govr scripts/frame-env.sh,
# 并给 ~/.local/aarch64-sysroot 补 arm64 vulkan headers/loader)。

BIN   := bin/chatterbox
FRAME := bin/chatterbox-frame

.PHONY: build frame clean

build:
	go build -o $(BIN) ./cmd/chatterbox

frame:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o $(FRAME) ./cmd/chatterbox

clean:
	rm -rf bin