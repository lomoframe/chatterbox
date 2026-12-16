# Phase 0-1 取画面组件实现方案

> 对应 QWEN.md「Phase 0 验证项」第 1 项 · 草案(2026-12-16),待真机验证
> 机制参考:`~/code/framecorder`(docs/how-it-works.md 及 src/kms.rs、src/grab.rs、src/gpu.rs、shaders/convert.comp)——**只作机制级参考,代码与依赖一律不引入本仓库**。

## 0. 关键结论:MVP 不需要 OpenXR 会话

语音闭环与画面理解都可以由 SteamOS 侧进程完成:面板捕获走 KMS(系统级),麦克风/扬声器走 PipeWire(系统级),均不依赖 XR 会话。因此话痨 MVP 实质上是一个"类 framecorder"的守护进程——与游戏并行运行、不抢会话、冲突面最小;OpenXR/glTF 形象是后续阶段,届时捕获与音频代码原样复用。

附带的好处:

- Phase 0-1 可先在 PC 上开发(KMS scanout 在 PC 上就是桌面画面,管线机制相同;UBWC tiling 是 Adreno 特有,PC 上部分行为有差异属正常);
- 开发与调试可全程走 ssh,不必一直戴着头显(framecorder 同样支持 ssh 操作)。

运行形态:MVP 先以 ssh 手动启动为主,开机自启/dashboard 入口后议。

## 1. 组件划分

```
chatterbox(Go 主进程)
├─ internal/kms        KMS 探测:card0 → CRTC/plane/fb id、vblank 时序
├─ internal/grab       helper 客户端:fb id → dmabuf fd(unix socket + SCM_RIGHTS)
├─ internal/vk         Vulkan 薄 cgo 封装(捕获所需子集,见 §3.2)
├─ internal/capture    编排:buffer 缓存 → compute(裁剪/降采样/反畸变)→ CPU 回读
├─ internal/pipe       PipeWire:麦克风 loopback 采集 + 播放(Phase 0-2)
├─ internal/omni       Qwen3-Omni 客户端:画面帧 + 音频 + 上下文 → 回复
└─ cmd/chatterbox-grab 特权 helper(独立小程序,单独安装,见 §2)
```

> internal/ 结构随 Phase 0 代码落地,不预建空目录。后续形象阶段会加 internal/xr(参照 `zuma/internal/xr`);届时 GL 渲染(形象)与 Vulkan 捕获并存,各自独立 device/queue,互不冲突。

## 2. 特权 helper(chatterbox-grab)

- **为什么必须**:内核只放行 `CAP_SYS_ADMIN` 进程把"别人的 framebuffer"导出为 dmabuf——这是内核安全边界,不是 framecorder 的设计选择,任何自行实现都绕不开;
- **职责单一**:unix socket 收 fb id → 回 dmabuf fd(SCM_RIGHTS)+ formatter/modifier 信息;别的一概不做;
- **权限不随主程序**:helper 是独立小文件,装到 `~/.local/lib/chatterbox/`(root 所有 + `cap_sys_admin+ep`,或对用户文件 setcap);主程序升级/替换不动它,权限不丢——framecorder 专门为此设计的教训;
- **语言**:建议 Go(`x/sys/unix` 裸 DRM ioctl,与主程序同一工具链,少一条构建线);C 备选(xraxes 式小工具);
- **安装与解锁**:SteamOS 开发者模式 + 用户密码,参照 framecorder 的 "unlock the panels" 流程;
- **未安装/未解锁时的降级**:无面板源,捕获组件暂不可用;降级源候选为 SteamVR headset view(`IVROverlayView`,Frame 上固定 1920×1080 左眼、只在"有人录制"时渲染,需接 OpenVR)——MVP 不做,仅记录。

## 3. 主进程捕获路径

### 3.1 KMS 探测(无特权)

- 打开 `/dev/dri/card0` → 开 universal planes → 找 active CRTC(面板分辨率与精确刷新率,由 pixel clock 推算)→ 该 CRTC 上 framebuffer 最大的 plane = VR 合成器输出;
- 每轮等 vblank,查询 plane 当前 fb id;时间戳统一用 vblank 的 `CLOCK_MONOTONIC`(与音频同时钟,便于日后对齐);
- **fb id 会被回收**(合成器重建 swapchain 后同一 id 指向不同 buffer)→ 用 dmabuf 的 **inode** 标识 buffer;
- **合成器可能还在画** → poll dmabuf fence,绝不读半帧;
- 合成器只在少数 buffer 间翻转 → 启动时各导入一次,之后每帧只是"选哪个已知的在屏上";
- Frame scanout 布局:**双眼并排、每眼 2160 px**、透镜畸变+色差已烘入,约 **37 MB/帧**——绝不能过 CPU。

### 3.2 Vulkan 导入与转换

- `VK_EXT_external_memory_dma_buf` 把 fd 导入为 device memory(零拷贝);`VK_EXT_image_drm_format_modifier` 保留 Adreno UBWC 压缩 tiling(不解压);
- 每次 dispatch 做 `VK_QUEUE_FAMILY_FOREIGN_EXT` ⇄ 本队列的 ownership transfer(GENERAL layout 进出),驱动不会背后重排图像;
- 一个 compute shader:裁剪 → 降采样(如 ≤1024 宽)→(阶段性)反畸变 → 输出小图 → staging buffer CPU 回读(几百 KB,开销可忽略)→ 交 Qwen3-Omni 客户端;
- shader 构建:GLSL → SPIR-V 预编译后 `go:embed` 进二进制(与单二进制约定一致;构建期需 glslc,Frame 镜像自带,PC 主机 Arch 可装);
- 1–5 fps 的用途下,framecorder 的高优先级队列、tile 分组、三通道色差优化都不需要;但 **fence + inode 的正确性必须保留**;
- **Go + Vulkan 是本阶段最大工程量**:没有现成成熟 Go 绑定,需按 `internal/gl` 模式(govr/zuma 先例)做薄 cgo 子集封装,估计 ~35–45 个 Vulkan 入口(instance/device/queue、command buffer、external memory + modifier 镜像导入、compute pipeline 与描述符集、staging 回读);
  - 备选 A:EGL 路径(`EGL_EXT_image_dma_buf_import_modifiers`)+ GL compute——可复用现有 GL 底子,但 Frame 的 GL 是 zink-on-Turnip,compute 支持与 UBWC modifier 行为需真机验证,不确定性高;
  - 备选 B:独立 C++/Rust 捕获子进程(xraxes 式),主进程经 socket 拿小图——隔离 GPU 工作与封装风险,但多一个进程与一层 IPC;
  - **推荐:先做薄 cgo Vulkan 封装**(framecorder 已证明同路径可行),若封装工作量明显超预期再切备选 B;
- 交叉编译:`~/.local/aarch64-sysroot` 需补 arm64 的 vulkan headers/loader(ALARM extra 仓库 `vulkan-headers`、`vulkan-icd-loader` 一类,具体包名以实际为准);引入 cgo 时按 govr `scripts/frame-env.sh` 的模式接好 frame 交叉编译环境。

### 3.3 反畸变分阶段策略

- **Stage 0(先跑通)**:不反畸变,直接裁优势眼区域 → 降采样 → 送 Qwen3-Omni;先回答"多模态模型能否理解带透镜畸变的画面"——若能,反畸变可长期保持简化;
- **Stage 1**:若 Stage 0 理解效果差 → 单眼反畸变:启动时用 SteamVR `ComputeDistortion`(97×97 网格/眼)建查找表,逐输出像素 Newton 法解面板位置,双线性采样(不做三通道色差校正、不做 tile 优化);注意**每眼在自己半边内是 180° 旋转扫描的**(framecorder 真机录出倒立画面才发现的坑);
- **Stage 2(如需)**:双眼 blend、完整色差校正——MVP 用不上,仅记录;
- Stage 1 依赖 SteamVR 镜头数据 → 需要接 OpenVR 客户端(参照 `zuma/internal/vr` shim);Stage 0 不需要接。

## 4. 真机验证清单(Phase 0-1 出口条件)

- [x] helper 安装/解锁流程跑通(2026-12-17,ssh + scripts/install-helper.sh,`sudo setcap cap_sys_admin+ep`)
- [x] 游戏运行中捕获"用户正在看到的画面"静帧:Frame 上抓到 SteamVR 库界面+透视(左右眼各 1024×1024 PNG)。实测扫描输出:4320×2160@120、fourcc `XR24`、modifier `0x0500000000000001`(QCOM UBWC 压缩)、pitch 17408;每眼 2160×2160,在扫描输出里**每眼 180° 倒置**(与 framecorder 记录一致),画面带透镜畸变(Stage 0 预期)
- [x] 开销(初步):Frame 上 `Grab` 单次平均 ~1.7ms(256 宽输出,120 次 soak),HeapAlloc 2.8MB;GPU/CPU% 未细分;
- [x] 长跑(初步):`captureprobe -soak 120` 连续抓取 0 失败、fd 稳态 16→16(预热 5 次后,首次导入的缓存 VkImage 各占 1 个 dma-buf fd);合成器重建 swapchain 的场景未专门构造
- [ ] 真机上 `WAIT_VBLANK` 可用(驱动初始化了 vblank,时间戳为真实 vblank 时刻);不可用时退化为按刷新率的节拍休眠(PC 上的 nvidia 专有驱动即如此)
- [x] Stage 0 静帧实送 Qwen3-Omni(Ollama `192.168.1.39:11434`,模型 `ninjasatwork/qwen3-omni-abliterated:30b`):能识别 VR 游戏库界面、多数游戏名与透视背景;**180° 倒置明显拖累文字识别**(转正后识别明显更准)→ 已加 `Config.Flip180`(着色器 push constant `flip`,28 字节;`captureprobe -flip`;单测通过);透镜畸变影响可控,Stage 1 反畸变继续缓;单轮响应约 30s(30B Q4 + thinking),实时对话需评估关 thinking/提速;
- [x] PC 开发路径:Vulkan 导入+着色器+回读用 udmabuf(linear)在 NVIDIA 驱动上实测通过;完整 KMS→helper 导出→Vulkan 导入在 Frame 真机跑通。

## 5. 风险与对策

- **Go Vulkan 封装工作量超预期** → 切备选 B(独立捕获子进程),主进程只做 socket + 收小图;
- **UBWC modifier 导入在真机失败** → 尝试其他 modifier/格式组合,或改走 EGL 路径验证;
- **Qwen3-Omni 对畸变 crop 理解差** → Stage 1 反畸变提前;
- **SteamOS 更新破坏 helper** → 权限在独立 helper 文件上,更新从不触碰它(framecorder 教训);
- **真机长时间不可用** → PC 开发路径 + ssh 远程调试。

## 6. 边界

- framecorder 代码/依赖一律不进本仓库(QWEN.md 开发约定),本方案只作机制级参考;
- 不做形象/XR 会话(暂缓,见 QWEN.md 开放问题);
- 不做操作执行器(Phase 2)。