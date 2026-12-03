# fego 原生 Wayland 支持：修改清单

## 1. 背景与目标

fego 在 Linux 上只有 X11 后端（`internal/platform/x11_linux.go`），在 Wayland 桌面上通过 XWayland 运行。XWayland 只能按整数倍缩放 X11 程序，系统缩放设为 125%、133%、150% 等分数时，程序先按逻辑分辨率绘制，再由合成器放大，文字和图标都会发虚。

例：2560×1600 屏幕、133% 缩放时，X11 程序只能画 1920×1200，再放大 1.333 倍显示。

目标：

- 新增原生 Wayland 后端，按物理分辨率绘制，分数缩放下也清晰。
- 保留 X11 后端，作为没有 Wayland 的桌面和 Wayland 初始化失败时的回退。
- 公开 API 保持不变，应用（如 sshsail）只需少量适配。
- 继续通过 purego 动态加载系统库，不引入 cgo。

## 2. 技术选型

| 问题 | 选择 | 理由 |
|---|---|---|
| 协议实现 | 用 purego 动态加载 `libwayland-client.so.0`，不自己实现线协议 | 与现有 libX11 的加载方式一致；EGL 必须使用 libwayland 的 `wl_display`/`wl_surface` 指针；文件描述符传递和事件队列由 libwayland 处理 |
| 发送请求 | `wl_proxy_marshal_array_flags`（libwayland ≥ 1.20） | 不是可变参数函数，purego 可以安全调用 |
| 接收事件 | 每个代理对象用 `wl_proxy_add_dispatcher` 注册一个 Go 分发回调 | 全进程只需一个 `purego.NewCallback`，避免为每个事件建立 C 函数表 |
| 协议描述 | 新增小型生成器，从协议 XML 生成 `wl_interface` 表和 Go 常量 | `wl_interface` 必须放在 C 内存中；手写容易出错 |
| 键盘 | 用 purego 加载 `libxkbcommon.so.0`，组合键用 xkb compose | Wayland 只提供 xkb 键位表，必须用 xkbcommon 解析 |
| 光标 | 优先用 `wp_cursor_shape_v1`；不支持时用 `libwayland-cursor.so.0` 加载主题 | GNOME 46+、KDE 6、Sway 都支持 cursor-shape |
| 分数缩放 | `wp_fractional_scale_v1` 加 `wp_viewporter` | 按物理像素分配缓冲，再用 viewporter 指定逻辑尺寸 |
| 窗口装饰 | 合成器支持 `zxdg_decoration_manager_v1` 时用系统装饰（KDE、Sway）；否则由 fego 自绘（GNOME） | GNOME 不提供系统装饰 |
| GPU 呈现 | EGL 加 `libwayland-egl.so.1`（`wl_egl_window`） | 复用现有 `egl_linux.go` 和 `gpu_desktop.go` |

## 3. fego 修改清单

阶段：P1 = 第一阶段，能用且清晰；P2 = 完善；P3 = 设为默认。

### 3.1 新增文件（`internal/platform/`）

| 文件 | 阶段 | 内容 | 验收 |
|---|---|---|---|
| `cmd/wlgen`（或 `internal/wlgen`） | P1 | 读取协议 XML，生成 `wl_interface`、`wl_message` 表（运行时在 C 内存中构建）、opcode 和枚举常量；随仓库提交协议 XML 的固定版本 | 生成结果可重复；`go generate` 后无差异 |
| `wayland_proto_linux.go` | P1 | 生成的协议绑定：`wl_display`、`wl_registry`、`wl_compositor`、`wl_surface`、`wl_region`、`wl_shm`、`wl_shm_pool`、`wl_buffer`、`wl_callback`、`wl_seat`、`wl_pointer`、`wl_keyboard`、`wl_touch`、`wl_output`、`wl_data_device_manager`、`wl_data_device`、`wl_data_source`、`wl_data_offer`、`xdg_wm_base`、`xdg_surface`、`xdg_toplevel`、`wp_viewporter`、`wp_viewport`、`wp_fractional_scale_manager_v1`、`wp_cursor_shape_manager_v1`、`zwp_text_input_manager_v3`、`zxdg_decoration_manager_v1`、`xdg_activation_v1` | 能与 mutter、KWin、Sway 完成 registry 枚举 |
| `wayland_lib_linux.go` | P1 | 用 purego 加载 libwayland-client：`wl_display_connect`、`wl_display_get_fd`、`wl_display_prepare_read`、`wl_display_read_events`、`wl_display_dispatch_pending`、`wl_display_flush`、`wl_display_roundtrip`、`wl_proxy_marshal_array_flags`、`wl_proxy_add_dispatcher`、`wl_proxy_destroy`；统一的事件分发回调 | 调用路径无分配，与 X11 后端每帧零分配的要求一致 |
| `wayland_linux.go` | P1 | `waylandBackend` 实现 `Backend`：连接、registry 绑定、`Run` 事件循环（poll 显示 fd 和唤醒 eventfd，空闲时阻塞）、`Wake`、`Quit`、按协议版本降级 | 空闲 CPU 为 0；从任意 goroutine 调用 `Wake` 都能及时唤醒 |
| `wayland_window_linux.go` | P1 | `waylandWindow` 实现 `Window`：`xdg_toplevel` 生命周期、configure/ack、标题、app_id、最小尺寸、关闭、最大化状态、`SetSize`、`Show`/`Hide`（附加空缓冲区）、`SetMaximized`、`Maximized`、`Activate`（xdg-activation 令牌） | 窗口能显示、调整大小、最大化/还原、关闭；app_id 与 `.desktop` 文件名一致，任务栏图标正确 |
| `wayland_shm_linux.go` | P1 | `memfd_create` 加 `wl_shm_pool`；**直接把内容画进共享内存缓冲**；按缓冲区释放事件复用缓冲，合成器及时释放时只用 1 块，被占用时才按需分配第 2 块；`damage_buffer` 只提交变化区域；新缓冲从上一帧复制未变化区域，以保持 `RegionPresenter` 和 `PixelScroller` 的语义；用 `wl_callback` 帧回调控制节奏；窗口隐藏或最小化时释放缓冲 | 光标闪烁、终端单行刷新只提交该行；内存占用见第 6 节；窗口不可见时不绘制 |
| `wayland_scale_linux.go` | P1 | 处理 `preferred_scale`（120 分之一单位）并换算成 `Event.Scale`；`wl_surface.preferred_buffer_scale` 用作回退；跨不同缩放的显示器移动时重绘；viewport 目标尺寸为逻辑尺寸 | 133% 时缓冲为 2560×1600、逻辑尺寸为 1920×1200，像素对齐 |
| `wayland_input_linux.go` | P1 | 指针 enter/leave/motion/button/axis/`axis_value120`/frame，合并为 `PointerMove`、`PointerDown`、`PointerUp`、`Scroll`；触摸板平滑滚动；焦点事件；键盘 keymap（mmap fd）、enter/leave、key、modifiers；按 `repeat_info` 用定时器**自行实现按键重复** | 键名与 X11 后端一致（复用现有键名映射测试）；重复速率与系统设置一致 |
| `xkb_linux.go` | P1 | purego 加载 libxkbcommon：context、从字符串创建 keymap、state、update_mask、keysym 获取、keysym 转 UTF-8、keysym 名称；xkb compose 处理死键 | 中、英、德键盘布局输入正确；Ctrl/Alt/Super 组合键正确 |
| `wayland_cursor_linux.go` | P1 | 把 `SetCursor` 名称映射到 cursor-shape（default、pointer、text、resize 等）；回退时用 libwayland-cursor 加载主题，尊重 `XCURSOR_THEME`/`XCURSOR_SIZE` 和缩放 | 各控件光标与 X11 后端一致，高分屏下大小正确 |
| `wayland_clipboard_linux.go` | P1 | `SetClipboard`：`wl_data_source` 加 `send(fd)` 写入；`Clipboard()`：读取 offer，通过 pipe 读取，期间继续分发事件，超时 1 秒；MIME 类型 `text/plain;charset=utf-8` | 与 GNOME 文本编辑器、浏览器互相复制粘贴 |
| `wayland_ime_linux.go` | P1 | text-input-v3：enable/disable、`set_cursor_rectangle`（来自 `TextInput` 的光标矩形）、`set_surrounding_text`（来自 `SetTextInputState`）、`preedit_string` 转 `TextEdit`、`commit_string` 转 `Text`、`delete_surrounding_text` | fcitx5 和 ibus 的拼音输入正常，候选框跟随光标 |
| `wayland_decor_linux.go` | P1 简版 / P2 完善 | 没有系统装饰时自绘：标题栏（标题、最小化/最大化/关闭按钮）、双击最大化、拖动（`xdg_toplevel.move`）、边缘调整大小（`resize` 加边缘方向）、右键窗口菜单（`show_window_menu`）、`set_window_geometry` 排除阴影区域；处理 maximized、tiled、activated 状态的外观 | GNOME 下能移动、缩放、贴边、最大化；未聚焦时标题栏变淡 |
| `wayland_linux_test.go` | P1 | 单元测试：缩放换算、按键映射、按键重复定时、缓冲复用与区域复制、装饰命中测试 | 普通 `go test` 可以运行，不需要合成器 |
| `wayland_headless_test.go` | P2 | 集成测试：需要时启动 `weston --backend=headless`，做窗口创建、configure、绘制、输入注入等冒烟测试 | 没有 weston 时跳过 |

### 3.2 修改现有文件

| 文件 | 阶段 | 修改 |
|---|---|---|
| `internal/platform/x11_linux.go` | P1 | `New` 改名为 `newX11`，并抽出 X11 专用的初始化 |
| `internal/platform/desktop_linux.go` | P1 | 新增 `New` 选择后端：`FEGO_BACKEND=x11\|wayland` 强制指定；P1 默认 X11，`FEGO_BACKEND=wayland` 时启用；P3 起，存在 `WAYLAND_DISPLAY` 且必需协议都可用时默认 Wayland；初始化失败时记录原因并回退 X11 |
| `internal/platform/egl_linux.go` | P2 | 支持 `EGL_PLATFORM_WAYLAND_KHR`；用 `wl_egl_window_create`/`resize` 跟随缓冲尺寸；保持 swap interval 为 0，由帧回调控制节奏 |
| `internal/platform/gpu_desktop.go` | P2 | 确认纹理尺寸随物理缓冲变化；窗口隐藏时释放纹理 |
| `internal/platform/platform.go` | P1 | `Options` 新增 `ClientDecorations bool`（后端回报是否需要自绘）；增加 `Backend()` 查询接口 |
| `internal/platform/atspi_linux.go` | P2 | Wayland 没有全局坐标：组件位置只报告窗口内坐标，屏幕坐标返回 0 |
| `internal/platform/tray_linux.go`、`dbus_linux.go` | — | 无需修改（基于 D-Bus，与显示协议无关），只需回归测试 |
| `app.go` | P1 | `X11Render` 注释说明它只对 X11 生效；`App` 新增 `Platform() string`（返回 `"x11"` 或 `"wayland"`），应用据此关闭 X11 专用功能；需要自绘装饰时由视图层插入标题栏 |
| `ui/`（新增 `titlebar.go`） | P1 | 自绘标题栏控件：与主题配色一致；按钮悬停和按下状态；区分可拖动区和按钮命中区；上报给后端做 move/resize |
| `README.md`、`README.zh-CN.md` | P1 | Linux 依赖：libwayland-client0、libxkbcommon0；可选 libwayland-cursor0、libwayland-egl1；说明 `FEGO_BACKEND` |
| `CHANGELOG.md` | 各阶段 | 记录新增后端和行为差异 |

### 3.3 Wayland 下的行为差异（写进文档）

- 应用无法读取或设置窗口的屏幕位置，只能保存和恢复尺寸与最大化状态。
- `Activate()` 只有拿到 xdg-activation 令牌（例如来自启动器或另一个实例）时才能把窗口提到前台，否则合成器只会提示“需要关注”。
- 没有 X11 窗口 ID，依赖 X 窗口 ID 的功能（如 zenity 的 `--attach`）不可用。

## 4. sshsail 适配清单

| 文件 | 修改 |
|---|---|
| `app.go` | 只在 X11 后端下才在窗口标题里加 PID，以便查找窗口；Wayland 下直接用正式标题 |
| `x11_linux.go` | `initDesktop` 在 Wayland 下跳过 xgb 连接和按标题查找窗口；`fileDialogParent` 返回 nil |
| `surface_linux.go`、`x11_linux.go`（远程桌面） | Wayland 下 RDP/VNC 不再用 X11 子窗口加 XRender，改用画布绘制（与 `desktop_native.go` 中 Windows/macOS 的实现相同）。需要把 `desktop_native.go` 的画布实现从 `darwin \|\| windows` 构建标签中拆出来，供 Linux 在运行时选择 |
| `restart_linux.go` | `finishRestart` 不再用 X11 `MapState` 判断新窗口是否已显示，改为在 fego 的 `OnReady` 后写入就绪字节（X11 和 Wayland 通用） |
| `window_state.go` | Wayland 下只保存和恢复尺寸与最大化状态，忽略位置 |
| `internal/x11fwd`、`internal/sshconn/x11.go` | 无需修改：SSH X11 转发连接的是本机 X 服务器，在 Wayland 下仍由 XWayland 提供 |
| `scripts/build-deb.sh` 及 rpm、pkg 打包脚本 | Depends 增加 `libwayland-client0, libxkbcommon0`，Recommends 增加 `libwayland-cursor0, libwayland-egl1` |
| `packaging/io.github.zatxm.SshSail.desktop` | 确认文件名与 app_id 一致，任务栏图标和分组才正确 |
| `README.md`、`README.en.md` | 将“Linux 桌面需要 X11 或 XWayland”改为同时支持 Wayland 与 X11，说明 `FEGO_BACKEND=x11` 回退方式 |
| 设置（可选） | “通用”中增加“显示后端：自动 / X11”，供出现兼容问题时回退 |

## 5. 分阶段计划

| 阶段 | 内容 | 预估代码量 | 完成标志 |
|---|---|---|---|
| P1 | 生成器、连接、窗口、共享内存呈现、分数缩放、键鼠、xkb、光标、剪贴板、输入法、简版自绘标题栏；`FEGO_BACKEND=wayland` 手动开启 | fego 约 3500–4500 行 | GNOME 133% 下 sshsail 清晰，终端、输入法、复制粘贴、窗口操作都正常 |
| P1-sshsail | 第 4 节全部适配 | 约 300–600 行 | X11 和 Wayland 下 sshsail 测试全部通过，远程桌面可用 |
| P2 | EGL GPU 呈现、完善自绘装饰、无障碍坐标、headless 集成测试 | 约 1000–1500 行 | GPU 开关在 Wayland 下可用；GNOME、KDE、Sway 手动验证通过 |
| P3 | 自动选择 Wayland 为默认；打包依赖；文档 | 少量 | 发布后无回退投诉，再移除“实验”标记 |

测试矩阵：

- 桌面：GNOME 51（100%、133%、200%）、KDE Plasma 6（150%）、Sway（1.25）
- 输入法：fcitx5、ibus
- 显示器：不同缩放的双显示器之间拖动窗口
- 呈现：GPU 开启和关闭
- 窗口状态：窗口最小化和隐藏后恢复

## 6. 资源占用评估

结论：**不会大幅增加，系统整体基本持平，部分场景更省**。应用自身的绘制量和内存会因“清晰”而增加，但这是按物理分辨率绘制的必然代价，同时省掉了 XWayland 这一层的复制和合成器的放大。

以 2560×1600、133% 缩放为例：

| 项目 | 现在（X11 经 XWayland） | 原生 Wayland | 说明 |
|---|---|---|---|
| 每次整窗重绘的像素 | 1920×1200 ≈ 230 万 | 2560×1600 ≈ 410 万 | 应用 CPU 约 **×1.78**；终端单行、光标闪烁等局部刷新的绝对开销很小 |
| 应用常驻内存 | 约 53 MB | 约 70–90 MB | 主要多出 1–2 块 16 MB 的共享内存缓冲；窗口隐藏时释放 |
| XWayland 进程 | 保存窗口副本（约 9 MB），并参与每帧复制 | 不参与 | 这部分内存和 CPU 省掉 |
| 合成器 GPU | 每帧按 1.333 倍过滤放大 | 1:1 直接合成 | GPU 负担略降 |
| GPU 模式显存 | 约 9 MB 纹理 | 约 16 MB 纹理 | 只在开启 GPU 呈现时 |
| 空闲 | 0 | 0 | 事件循环同样无事件时阻塞 |
| 字形缓存 | — | 约 ×1.78 | 字号按物理像素变大；已有缓存上限，不会无限增长 |

在 100% 或 200% 等整数缩放下，两种后端的绘制像素数相同，原生 Wayland 因少了 XWayland 一层，整体更省。

控制开销的措施（已列入清单）：

- 直接画进共享内存缓冲，不再保留一份完整的帧副本。
- 合成器及时释放缓冲时只用 1 块，被占用时才分配第 2 块。
- 只提交变化区域；用帧回调控制节奏，窗口不可见时不绘制。
- 窗口隐藏或最小化时释放缓冲和 GPU 纹理。
- 继续复用本次加入的图标遮罩缓存；新代码同样要求每帧零分配。

## 7. 风险

| 风险 | 应对 |
|---|---|
| GNOME 不提供系统装饰，自绘标题栏的观感和交互要与系统一致 | P1 先做简版，P2 参照 libadwaita 的尺寸和配色完善 |
| 不同合成器支持的协议和版本不同 | 启动时检查必需协议，缺少时回退 X11 并记录日志 |
| 输入法在不同输入法框架和合成器组合下行为有差异 | 按测试矩阵逐一验证；保留 `FEGO_BACKEND=x11` 回退 |
| purego 回调数量有限 | 只注册一个通用分发回调 |
| 剪贴板读取是异步协议，而 `Clipboard()` 是同步接口 | 读取期间继续分发事件，并设超时 |


## 当前启用方式

在 Wayland 会话内设置 `FEGO_BACKEND=wayland` 启动应用，例如 `FEGO_BACKEND=wayland go run ./examples/gallery`。应用可在 `WhenReady` 读取 `app.Platform()`。未设置环境变量时仍走 X11。桌面选择和 SshSail 适配按上面的独立阶段推进。

共享内存路径直接在映射的设备像素缓冲里绘制。EGL 可通过现有的 `WindowOptions.GPU` 或 `SetGPUEnabled` 启用。优先使用合成器提供的装饰和光标协议，缺少装饰协议时使用与 Fego 主题配色一致的标题栏。

Wayland 绑定使用固定版本的协议 XML。`go generate ./internal/platform` 可重新生成 Go 协议表。普通测试涵盖缩放换算、局部像素移动、重复按键时序和标题栏命中。准备独立的 Weston 会话后，设置 `WAYLAND_DISPLAY` 并运行 `FEGO_WAYLAND_TEST=1 go test -run TestWaylandNative ./internal/platform`。在具备硬件 OpenGL 的会话里，用 `FEGO_WAYLAND_GL_TEST=1 go test -run TestWaylandEGL ./internal/platform` 验证 EGL。系统只在合成器提供 suspended 状态时通知应用释放最小化窗口的缓冲，主动隐藏总是释放。
