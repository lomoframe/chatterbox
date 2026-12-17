# QWEN.md — 话痨 (chatterbox)

> Steam Frame VR AI 伴侣应用 · 需求与架构草案 v0.4(2026-12-16 需求讨论定稿)

## 项目概述

**话痨** 是跑在 Steam Frame(Valve 的 ARM64 SteamOS 头显)上的 VR AI 伴侣应用,参照 PICO 上豆包助手的体验:

- 有自己的 3D 角色形象(glTF 模型),在 VR 空间里陪伴用户;
- **常开语音交互**(VAD 自动断句),能实时"看着"当前画面,围绕它聊游戏攻略、系统操作;
- 画面理解(文本+画面帧)走内网多模态模型 **qwen4**(Ollama,待部署);语音识别与合成都在本地:**Paraformer ASR** + **MeloTTS**(均经 go-speech Go+ONNX 实现);
- 产品形态是**伴随应用**:与其他 app(游戏、系统界面)并行运行;
- 取画面采用**面板级(KMS scanout)捕获**:拿到的是用户真正看到的一切(游戏、passthrough、overlay、dashboard 全都包含),机制已由 framecorder 在 Frame 真机验证;本项目**自行实现**该机制(见「取画面机制研究」);
- 后续(Phase 2+)具备有限操作权限:游戏内文字输入、游戏启动/关闭、窗口大小位置调整等。

技术栈:**Go + OpenXR**(原生 cgo,单二进制交付),复用 `zuma`/`govr` 已验证的工具链与绑定。

## 已确认需求决策(2026-12-16)

| 决策项 | 结论 |
|---|---|
| 目标设备 | Steam Frame(ARM64 SteamOS),独立运行,不依赖 PC tether |
| 技术栈 | Go + OpenXR(绑定参考 `zuma/internal/xr`) |
| 产品形态 | 伴随应用(与游戏/系统应用并行),不是"话痨即 VR 空间宿主" |
| 形象 | 3D 模型(glTF)方向已定;**设计与 VR 前端显示方式暂缓**(候选:OVR 叠加面板,见开放问题) |
| 交互方式 | 语音为主;**常开 + VAD 自动断句**(非按键触发) |
| 画面来源 | VR 渲染画面;覆盖三类场景:本机原生游戏、PC 串流游戏、系统日常操作 |
| 取画面机制 | 自行实现 KMS scanout 捕获;机制学习自 [framecorder](https://github.com/coah80/framecorder),**不引入其代码/依赖** |
| 视觉后端 | **内网多模态模型 qwen4**(Ollama `qwen4:latest`,文本+画面帧→文本;**完全放弃 Qwen3-Omni**) |
| 语音链路 | **ASR 本地 Paraformer**(go-speech,16k 单声道 PCM,~0.1s/句);**TTS 本地 MeloTTS**(go-speech);麦克风采集/播放走 SteamOS PipeWire loopback |
| 操作权限 | Phase 2+,**MVP 不含**;方向:游戏内文字输入、游戏启动/关闭、窗口大小位置调整 |
| MVP 边界 | 语音 + 视觉先行;**形象模块暂缓**(显示方式未定,晚点推进) |
| 隐私约束 | AI 链路全走内网,不依赖外网 API;画面不出内网 |

## 内网 AI 服务接入(2026-12-17 实测)

- **对话/视觉模型:qwen4:latest**(已定,2026-12-17):Mac 上的 Ollama(`http://192.168.1.39:11434`),`qwen4:latest`(mlx runner,qwen4_moe 56.8B,nvfp4;capabilities: completion / vision / tools / thinking)。热态单轮带图 ~0.6–1.0s,回答质量好、不复读。
  - **该模型 `/api/show` 的 template 也只有 `{{ .Prompt }}`(缺 ChatML 模板)**,`/api/chat` 多轮会失效(复读上一条回复) → `internal/omni` 自己拼 ChatML(`<|im_start|>role\n...<|im_end|>\n`,末尾 `<|im_start|>assistant\n`)走 `/api/generate`,图片放 `images` 字段;`think:false` 默认关;`cleanReply` 清理偶发漏出的 `</think>` 段。
  - 已实现:`internal/omni` + `cmd/omniprobe`。
- **Qwen3-Omni 已完全放弃**(2026-12-17):其 ASR 走模型很慢(~0.5–0.7s/句)、有概率泄漏思考内容或复读用户原话/提示词;ASR 改为本地 Paraformer,对话换 qwen4。
- **本地 ASR(已定,2026-12-17)**:go-speech 的 **Paraformer** 引擎(Go + ONNX purego,16k 单声道 S16LE 输入,中英混合)。已实现 `internal/asr` + `cmd/asrprobe`。部署:`~/.local/share/chatterbox/paraformer_weights/`(ModelScope/HF getcharzp/go-speech 的 paraformer_weights:`model.int8.onnx` 243MB、`tokens.txt`、`am.mvn`;可选标点模型 `punctuation_model.onnx` 294MB + `punctuation_tokens.json`,存在就自动加载)。实测主机:加载 ~0.6s,识别 1.8s 语音 ~74ms,往返准确(偶有同音字错,如“光剑→关键”)。onnxruntime 与 TTS 共用 `~/.local/lib/chatterbox/onnxruntime_<GOARCH>.so`。
- **TTS**:Ollama `/v1/audio/speech` 对旧模型返回 400 → **本地 MeloTTS**(见下)。
- **本地 TTS(已定,2026-12-17)**:参考 GetcharZp/go-speech 的 MeloTTS 引擎(Go + ONNX,onnxruntime 由 purego 运行时加载、无需 cgo,支持中英混合)。已实现 `internal/tts` + `cmd/ttsprobe`。部署:`~/.local/lib/chatterbox/onnxruntime_arm64.so`(须 ORT 1.23.x——HF 仓里那份 arm64 是 1.22 不兼容,用 onnxruntime 官方 release v1.23.2 linux-aarch64)、`~/.local/share/chatterbox/melo_weights/`(model.onnx / tokens.txt / lexicon.txt,HF getcharzp/go-speech)。实测:主机 RTF 0.16(加载 1.1s);Frame 加载 ~2s、RTF≈0.7(合成 2.9s 语音约 2s);播放走 `internal/pipe`。
- 回复复读防护(app 层):对话结果去掉“用户原话”前缀、纯复读换更严提示重试一次,避免进 history 滚雪球。
- **技能(skill)机制(2026-12-17)**:`internal/skill` 注册表 + 提示词约定的工具调用(模型模板缺失,用不了原生 tool_calls:在 system prompt 写技能说明,模型需要时只输出一行 `{"tool":"<名>","arguments":{...}}`,app 解析执行后把结果回给模型继续生成最终回复,`Parse` 容忍模型在 JSON 前后漏出文字)。内置技能 `set_language`:切换回复输出语言(默认简体中文,zh/en/ja/ko;语音说“以后用英文回答”即可切换,后续轮次持续生效)。
- **操作类技能(2026-12-17)**:`internal/ops` 注册 `open_app` / `close_app` / `open_game` / `close_game` / `open_url` / `search_web`(程序/游戏名列表在启动时从已安装 .desktop 与 Steam appmanifest 发现并写进技能说明)。实现:程序用 `gio launch <desktop>` 启动、flatpak 程序用 `flatpak ps/kill` 关闭、本地程序按 `/proc` 精确可执行路径找进程关闭;Steam 游戏用 `steam steam://rungameid/<appid>` 启动,按进程环境变量 `SteamAppId`/`SteamGameId` 找游戏进程关闭;Chrome 走 flatpak desktop 条目,`gio launch <chrome.desktop> <url>` 打开网址,`search_web` 走百度(`https://www.baidu.com/s?wd=`,可配)。**打开直接执行;关闭类先挂起,模型复述确认问题,下一轮由 qwen4 判断用户回答(confirm/cancel/other),确认后才执行**;待确认时其它语句会取消挂起。只从本机 desktop/manifest 解析目标,不把模型文本拼进 shell。验证工具 `cmd/opsprobe`(`-list`, `-do open-app|close-app|open-game|close-game|open-url|search -arg ... [-yes]`);已在 Frame 真机验证 Chrome 打开/搜索/关闭与游戏空闲关闭路径。

## MVP 范围(v0.1)

**包含:**

1. **形象**(暂缓——VR 前端显示方式未定,晚点推进):3D glTF 角色,基础动画(idle / 说话 / 看向用户);
2. **语音闭环**:麦克风常开采集 → VAD → 本地 Paraformer(ASR)→ 内网 qwen4 对话 → 本地 MeloTTS → 播放;
3. **画面理解**:自行实现的面板捕获组件取当前 VR 画面 → 降采样 → 送内网 qwen4(带画面帧+上下文),支持"看着画面聊"。

**不包含(Phase 2+):** 文字输入注入、窗口大小位置调整及完整权限分级模型(基础的程序/游戏启停与 Chrome 网址/搜索已由操作类技能实现);barge-in 打断、唤醒词等体验增强(MVP 后评估)。

## 架构草案

```
┌─────────────── Steam Frame (ARM64/SteamOS) ────────────────┐
│  话痨 (Go + OpenXR 单二进制)                                │
│  ├─ 形象渲染: glTF + 骨骼动画/口型(暂缓)               │
│  ├─ 画面采集: KMS scanout → dmabuf → 降采样 → 内网          │
│  │    └─ 特权 helper(独立小组件,CAP_SYS_ADMIN)           │
│  ├─ 语音 I/O: PipeWire 麦克风采集 + VAD ⇄ TTS 播放          │
│  └─ 操作执行器(internal/ops): 程序/游戏启停、Chrome 网址/搜索 │
└────────────┬────────────────────────────────────────────────┘
             │ 内网 (WiFi/LAN)
            ▼
  ┌─────────────────────────────────────────┐
  │ qwen4 多模态服务(Ollama)           │
  │  · 视觉理解 + 对话(画面帧+历史)   │
  └─────────────────────────────────────────┘
```

语音环:麦克风 → VAD 断句 → 本地 Paraformer(ASR)→ 文本 + 当前画面帧 + 历史 → 内网 qwen4 → 回复文本 → 本地 MeloTTS(分句流式)→ PipeWire 播放。全链路已在 Frame 真机跑通。

## 取画面机制研究(framecorder 学习笔记)

> 来源:https://github.com/coah80/framecorder(MIT,coah80)。
> **约束:只学习机制,不引入其代码与依赖,全部在本项目自行实现。**
> 它证明的关键结论:面板级捕获在 Frame 上可行、开销极低(GPU ~0.45 ms/帧,单眼)、且拿到的是合成器真正扫描出的画面(含 passthrough/overlay/dashboard),不是 SteamVR 镜像窗口的"代理画面"。

完整管线(framecorder 的做法,供机制参考):

1. **KMS 直读显示控制器**(`src/kms.rs`):打开 `/dev/dri/card0`,开 universal planes,找 active CRTC(得到面板分辨率与精确刷新率,由 pixel clock 推算);找该 CRTC 上 framebuffer 最大的 plane = VR 合成器输出;每帧等 vblank 后查询 plane 当前正在扫描的 framebuffer id。VR 合成器是 DRM master,但任何进程都能"看"。
2. **特权 helper 导出 dmabuf**(`src/grab.rs`、`src/bin/framecorder-grab.rs`):**读别人的 framebuffer 内核只放行 `CAP_SYS_ADMIN`**——这是内核安全边界,任何自行实现都绕不开。framecorder 的做法:安装期把一个小 helper(root 所有、带 cap_sys_admin)放到 `~/.local/lib/framecorder`,它只做一件事:把 framebuffer id 变成 dmabuf fd,经 unix socket(SCM_RIGHTS)递回;主程序不持权限,升级不丢。安装需要 SteamOS 开发者模式 + 用户密码("unlock the panels")。
3. **Vulkan 零拷贝导入**(`src/gpu.rs`):`VK_EXT_external_memory_dma_buf` 把 fd 按原样导入为 device memory;`VK_EXT_image_drm_format_modifier` 保留 Adreno 的 UBWC 压缩 tiling(不解压);每次 dispatch 做 `VK_QUEUE_FAMILY_FOREIGN_EXT` ⇄ 本队列的 ownership transfer(GENERAL layout 进出),驱动不会背后重排图像。
4. **反畸变 + 转换 compute shader**(`shaders/convert.comp`、`src/lut.rs`、`src/tiles.rs`):启动时用 SteamVR `ComputeDistortion`(97×97 网格/眼)建一次查找表,算出最宽无黑边视图(~77° 方或 64°×96° 高,边缘再收 3%);逐输出像素 Newton 法解面板位置,R/G/B 三通道各自解(抵消色边);shader 按 32×8 tile 分组、specialization constants 烘死分支、catmull-rom 锐化采样、直写 NV12。跑在高优先级 Vulkan 队列上(low priority 在重游戏里会饿死、撕裂——合成器每帧画进同一个 scanout buffer)。
5. **时序**:帧率默认=面板刷新率(72/90,120/144 时取半);每轮等 vblank,时间戳用 vblank 的 `CLOCK_MONOTONIC`;编码器忙就丢帧不阻塞;95°C 或 BCL 限流触发时降半帧率半码率,回落到 88°C 以下 30 s 恢复。

实现要点/坑(自行实现时同样会遇到):

- **framebuffer id 会被回收**:合成器重建 swapchain 后同一 id 指向不同 buffer → 用 dmabuf 的 **inode** 标识 buffer;
- **合成器可能还在画**:poll dmabuf 的 fence,绝不读半帧;
- **合成器只在少数 buffer 间翻转**:每个 buffer 启动时导入一次,之后每帧只是"选哪个已知的在屏上";
- Frame 的 scanout 是**双眼并排、每眼 2160 px**、透镜畸变+色差已烘入,约 **37 MB/帧**——绝不能过 CPU;
- **每眼在自己半边内是 180° 旋转扫描的**(SteamVR 描述面板是正的)——真机录出来倒立才发现的坑;
- 无特权时的降级源:SteamVR headset view(`IVROverlayView`,Frame 上固定 1920×1080 左眼,且只在"有人录制"时渲染,吃游戏 ~0.45 ms GPU/帧)。

**话痨与 framecorder 的差异(自行实现时简化):**

| 维度 | framecorder | 话痨 |
|---|---|---|
| 目的 | 录视频(72/90 fps 连续) | 给 LLM 看静帧(1–5 fps 或按需) |
| 反畸变 | 全功能(三通道色差、tile 优化) | 可大幅简化:单眼(优势眼)平面视图,双线性即可;甚至可先直接送 raw crop 验证理解效果 |
| 输出 | NV12 → 硬件编码器 → mp4 | 降采样小图(如 ≤1024 宽)→ CPU 回读(几百 KB,开销可忽略)→ 内网送 qwen4 |
| 音频 | 游戏声+麦克风混音、ducking、AAC | 只要麦克风→ASR;TTS 播放走另一条路 |
| 编码器/muxer/clip/同步 | 全套 | **全部不需要** |
| 不引入 | — | framecorder 代码/依赖一律不进本仓库 |

## 音频链路事实(SteamOS/PipeWire,真机约束)

- 麦克风**只能从 SteamOS 的 loopback 采集**:`/etc/wireplumber/wireplumber.conf.d/10-access.conf` 限制 app 只能 link "Built-in Audio Capture" 之类的 loopback 节点(原始采集、EQ、**回声消除**、降噪串成链),其余节点拒绝 link;
- 系统链路自带 AEC/NS → **常开 VAD 的 TTS 回声问题有系统级解法**(待真机验证效果);
- **头显离头自动静音麦克风**(桌上测试会无声,属预期);
- 蓝牙耳机会被 wireplumber 切到通话 profile(HSP/HFP),游戏声变电话音质 → 默认用 Frame 自带 mic;
- 游戏音频:PipeWire capture stream 设 `stream.capture.sink`(监听默认输出的 monitor),标记 passive;
- framecorder 的 ducking 参数可作参考:人声时游戏声降 6 dB(至多 26 dB),15 ms 落入、停说 0.4 s 后约 0.5 s 恢复。

## 可复用现有资产

| 资产 | 位置 | 用途 |
|---|---|---|
| Go + OpenXR cgo 绑定 | `~/code/zuma/internal/xr` | OpenXR 会话、GLX 每眼渲染、alpha 混合 passthrough;所在工程已在 Frame 真机验证 |
| OpenVR shim | `~/code/zuma/internal/vr`、`~/code/govr` | 备选/对照 VR 路径 |
| glTF 加载 + 蒙皮 + 动画 | `~/code/zuma/internal/gltf`、`~/code/gltfplayer` | 形象渲染管线(Go 实现,含 LINEAR/STEP/CUBICSPLINE 采样) |
| 中文字体子集 | `~/code/govr/internal/font`、`zuma/internal/font` | VR 内中文文本渲染(go:embed 思源黑体子集) |
| OpenAL 音频 | `~/code/zuma/internal/audio` | 播放侧参考(**麦克风采集无现成代码,需新增**;注意 SteamOS 上应走 PipeWire 而非仅 OpenAL) |
| Steam Frame 交叉编译工具链 | `govr`/`zuma` 的 `make frame` + `scripts/frame-env.sh` | ARM64 sysroot(`~/.local/aarch64-sysroot`,Arch Linux ARM 包解包) |
| OpenXR 头文件/规范 | `~/code/OpenXR-SDK` | 绑定与规范参考 |
| xraxes | `~/code/xraxes` | C++ OpenXR 最小示例;证明 Frame 的 OpenXR loader 位于 `/opt/steamvr/bin/linuxarm64`(SteamVR 提供) |
| framecorder(仅机制参考) | `~/code/framecorder`(本地参考克隆)· https://github.com/coah80/framecorder | 取画面机制学习笔记见上;**代码不引入本仓库** |

## Frame 真机技术事实(已验证)

- ARM64 SteamOS(Snapdragon 8 Gen 3 / Adreno 750);GLX 走 zink on Turnip/Adreno;`zuma` 实测 1728×1728/眼、4× MSAA、~120 fps;
- 二进制 glibc 符号上限 GLIBC_2.38;X11 应用经 XWayland 运行;
- SteamVR 提供 OpenVR 与 OpenXR loader(`/opt/steamvr/bin/linuxarm64`);
- ARM64 上桌面窗口默认帧缓冲 MSAA 必须关闭,否则 `glfwSwapBuffers` SIGSEGV;
- 对话显示窗口(`internal/ui`,GLFW+GL 3.3 core,内嵌思源黑体子集显示 ASR/回复;`-no-ui` 可关):GL 上下文绑定调用线程,`ui.New` 内 `runtime.LockOSThread()`,否则 goroutine 迁移后 GL 调用在 `libGLdispatch` 随机位置崩溃(同 zuma);
- 交叉编译:`aarch64-linux-gnu-gcc` + ALARM sysroot,细节见 `~/code/govr/README.md`「构建与运行」。

## Phase 0 验证项(MVP 开工前,按风险排序)

1. **取画面组件自行实现**(方案见 `docs/capture-plan.md`):机制已被 framecorder 证明可行,剩余是工程落地——
   - 特权 helper 的形态与安装流程(CAP_SYS_ADMIN 小工具 + socket;SteamOS 开发者模式/密码;"unlock panels"式安装体验);
   - 集成形态:话痨进程内嵌 Vulkan 捕获路径 vs 独立捕获组件(进程内需要 Vulkan device,与现有 GL 渲染路径并存);
   - 简化反畸变 + 低分辨率回读 → 内网发送的端到端验证;
   - **产出:话痨版捕获组件跑通,能把"用户正在看到的画面"以静帧形式送进程序。**
2. **麦克风采集集成**:PipeWire loopback 路径、系统 AEC 对 TTS 回声的实际效果、离头静音行为确认。
3. **端到端延迟预算**:本地 ASR/TTS + 内网 qwen4 全链路;建议先定指标(如首轮语音回复首音 < 2 s)再细化流式形态。

## 开放问题(后续决定)

- [x] **TTS 路线**:已定 → 本地 MeloTTS(Go+ONNX purego,参考 go-speech;2026-12-17 定,Frame 实测通过)
- [x] ASR 路线(2026-12-17):本地 Paraformer(go-speech);视觉+对话走内网 qwen4(组件式:本地 ASR → 文本+画面 → qwen4 → 本地 TTS)
- [ ] qwen4 对话细节:送帧分辨率/频率策略、上下文管理、system prompt 调优(有时回答偏长)、流式输出与打断
- [ ] **形象 VR 前端显示方式(暂缓,晚点推进)**:候选 OVR(OpenVR)叠加面板——framecorder 的 dashboard tab 即此类机制在 Frame 上与游戏并行运行的已验证实例,但 3D glTF 形象在 overlay 上同屏渲染未验证(overlay 通常是平面 UI 面板,需离屏渲染→overlay 纹理);其他候选:系统级集成、或"无游戏时形象可见、游戏中仅语音+视觉"。定了之后再推进形象设计(概念稿 → Blender 建模 → 动画清单)
- [ ] 口型方案:音频驱动下颌 vs viseme 预设
- [ ] Phase 2 操作权限模型:白名单免确认 vs 语音确认的边界
- [x] 仓库初始化(2026-12-16):git、go.mod、Makefile、cmd/ 骨架、docs/capture-plan.md;internal/ 随 Phase 0 代码落地

## 开发约定

- 语言:Go(cgo 绑定参照 zuma);文档与注释用中文;
- 交付:单二进制,`make frame` 交叉编译;运行期不依赖外部资源文件(字体等走 go:embed 子集);
- AI 服务全走内网,代码不得依赖外网 API;画面数据不出内网;
- **framecorder 只作机制参考,其代码与依赖一律不进入本仓库;捕获组件自行实现**;
- 动 Frame 真机前,先读 `~/code/govr/README.md` 的工具链与踩坑记录;
- 部署(参照 zuma):`make deploy` 把 `bin/chatterbox-frame` 传到 Frame 的 `~/Games/chatterbox/chatterbox`,图标传 `~/.local/share/icons/hicolor/512x512/apps/chatterbox.png`,并写 `~/.local/share/applications/chatterbox.desktop`;正式使用由用户在桌面应用列表手动启动(不自动拉起)。