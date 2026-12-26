# fego

**English** | [简体中文](README.zh-CN.md)

A lightweight Go toolkit for native desktop, mobile, and browser UI. Linux, Windows, and macOS desktop builds use pure Go. Android and iOS use their native SDKs.

Build layouts, forms, data views, and text editors with retained Go controls and light and dark themes using the [shadcn Neutral color tokens](https://ui.shadcn.com/docs/theming#default-theme-css).

[Example](examples/gallery/main.go) · [Performance data](benchmarks/README.md) · [Changelog](CHANGELOG.md) · [CI](https://github.com/zatxm/fego/actions/workflows/ci.yml)

| Light controls | Dark controls |
| --- | --- |
| ![Light controls](docs/images/controls-light.png) | ![Dark controls](docs/images/controls-dark.png) |

## Supported platforms

| Platform | Window system | Architectures |
| --- | --- | --- |
| Linux | X11, XWayland, or native Wayland (opt-in) | amd64, arm64 |
| Windows | Win32 | amd64, arm64 |
| macOS | Cocoa | amd64, arm64 |
| Android | Native activity | arm64, amd64 |
| iOS | UIKit | arm64 |
| Browser | Canvas | WebAssembly |

Linux uses X11 by default. Set `FEGO_BACKEND=wayland` to use the native Wayland backend and render at the compositor’s fractional scale. Startup falls back to X11 if the Wayland connection or required protocols are unavailable. Use `FEGO_BACKEND=x11` to choose X11 explicitly. In `WhenReady`, call `app.Platform()` to check the selected backend.

Native Wayland needs `libwayland-client.so.0` (libwayland 1.20 or newer) and `libxkbcommon.so.0`. On Debian and Ubuntu, install `libwayland-client0` and `libxkbcommon0`. The optional `libwayland-cursor0` supplies themed cursors on older compositors. Opt-in GPU presentation additionally needs `libwayland-egl1` and a working EGL/OpenGL driver. X11 uses MIT-SHM when available and falls back to ordinary uploads.

CJK text needs system fonts with the appropriate glyphs. Noto Sans CJK is recommended on Linux. Windows and macOS use system fonts. An embedded Go font is used when no suitable system Latin font is available.

## Quick start

Install Go 1.27.5 or newer. In an empty directory, run these commands to create a project and add Fego.

```sh
go mod init example.com/hello-fego
go get github.com/zatxm/fego/v26
```

Create `main.go`:

```go
package main

import (
	"log"
	"strconv"

	"github.com/zatxm/fego/v26"
	"github.com/zatxm/fego/v26/ui"
)

func main() {
	count := 0
	label := ui.Text("0").FontSize(40).Bold()
	button := ui.PrimaryButton("Increment", func() {
		count++
		label.SetText(strconv.Itoa(count))
	})
	doc := ui.View(ui.Column(label, button).Center().Padding(24))
	if err := fego.Run(fego.WindowOptions{
		Title: "Hello fego", Width: 400, Height: 300, Content: doc,
	}); err != nil {
		log.Fatal(err)
	}
}
```

Run the application or build an executable:

```sh
go run .
go build .
```

For Android and iOS build instructions, see [Mobile](docs/mobile.md).

## Run the gallery

Clone the repository to explore forms, tables, dialogs, page navigation, and theme switching:

```sh
git clone https://github.com/zatxm/fego.git
cd fego
go run ./examples/gallery
```

Use command-line options to start with a dark theme or save a window screenshot:

```sh
go run ./examples/gallery -dark
go run ./examples/gallery -snapshot gallery.png
```

## Run in a browser

Build the same Go controls as WebAssembly and serve them over HTTP.

```sh
mkdir -p /tmp/fego-web
cp examples/web/index.html examples/web/main.js /tmp/fego-web/
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" /tmp/fego-web/
GOOS=js GOARCH=wasm go build -o /tmp/fego-web/app.wasm ./examples/studio
python3 -m http.server 8080 --directory /tmp/fego-web
```

Open `http://localhost:8080`. The app mounts into the element with ID `fego`. Give that element a height and add `data-fego-fill` to have windows follow its dimensions. Serve `wasm_exec.js` from the same Go toolchain used to build the app. The demo accepts `?dark` for the dark theme and `?video=sample.webm` if you place that file next to `app.wasm`.

## QR codes

The optional [qr package](qr) reads one code locally. Use `qr.Decode` for PNG or JPEG bytes, `qr.DecodeFile` for a local file, or `qr.DecodeImage` for an existing image. The decoder accepts up to 16 megapixels and 32 MiB of encoded data.

Open `qr.ShowCamera` from a button in a mounted window. The [example](examples/qr/main.go) handles success, cancellation and errors without printing the result. Pass `Options.PickImage` to offer your own photo picker. Validate the decoded text before acting on it. See [mobile setup](docs/mobile.md#qr-scanner) for permissions. A macOS app bundle needs `NSCameraUsageDescription` to use the camera.

On desktops, call `qr.ScanScreen(ctx)` from a worker after a user gesture. Windows and X11 read the visible desktop. macOS prompts for a selection. Wayland uses the desktop screenshot portal, which may save the image according to desktop settings. Browser builds support image decoding only.

## System tray and multiple windows

Run `go run ./examples/tray` inside a desktop session with tray support. The example starts in the tray, opens a window from its menu and keeps running after that window closes. Choose **Quit** from the tray to exit.

Set `AppOptions.ID`, `Name` and `Icon` before `Run`. On Linux, match the ID to your desktop entry's `StartupWMClass`. On Windows, use the same AppUserModelID for packaged shortcuts. On macOS, set the bundle identifier in the app's Info.plist. The bundle and installer also provide the icon shown by the file manager.

Use `Window.Show`, `Hide` and `Activate` to control a specific window. Register `Window.OnClose` to intercept a close request. `AppOptions.KeepAlive` allows apps to run with no windows and `app.Quit()` exits the whole app.

Create trays and update their menus on the UI thread. From worker goroutines, use `app.Post`. Linux needs a StatusNotifierItem host on the session bus. `Tray.Available()` reports whether a host is available. Primary click and tooltip presentation depend on the desktop. The macOS menu bar opens an attached native menu on click.

## Widgets and features

| Category | APIs |
| --- | --- |
| Layout | Box, Row, Column, Grid, Card, ScrollView, spacing, padding, sizing, and alignment |
| Basic widgets | Text, RichText, Button, PrimaryButton, Checkbox, Radio, Switch, Separator, Image |
| Forms | TextInput, TextArea, password fields, Field, Form, Select, ComboBox, Autocomplete, SearchField, MultiSelect, TokenField, InputGroup, InputOTP, NumberInput, Stepper, DecimalInput, TimeInput, ColorPicker, Slider, RangeSlider, Rating, Progress |
| Navigation and feedback | Tabs, Segmented, Accordion, Breadcrumbs, Sidebar, CommandPalette, Pagination, Menu, Dropdown, SplitButton, Dialog, Sheet, Drawer, Toast, Badge, Avatar |
| Data | List, VirtualList, Table with column sorting, Tree with expand/collapse, LineChart, BarChart, AreaChart, StackedBarChart, PieChart |
| Dates and documents | Calendar, DatePicker, CodeEditor, Editor, MarkdownEditor, Diff, Merge |
| Drawing and media | Canvas, Painter, Path, EaseInOut, Spring, Keyframes, Timeline, Video, optional GPU presentation and GLSL shaders |
| Input | Mouse, scrolling, Tab and arrow keys, Unicode, selection, clipboard, undo, system input method text commits |
| Accessibility | Linux AT-SPI, Windows MSAA, macOS NSAccessibility, browser ARIA |

Use `Sheet` with `Document.ShowSheet` for a right-side panel. Use `Drawer` with `Document.ShowDrawer` for a bottom panel that you can drag down to dismiss.

Use `ui.PaginationWithTotal(page, pages, total, onChange)` to show the page and record counts. Click the current page in the readout, type a page number, and press Enter to jump.

### Floating field labels

Use `FloatingLabel` to keep a title inside an empty field and move it into the top outline when the field has a value. Clearing the value moves it back inside, including while the field has focus. The title also names the control for assistive technology.

```go
name := ui.TextInput("").FloatingLabel("Name")
region := ui.Select([]string{"Shanghai", "Tokyo"}, -1).FloatingLabel("Region")
```

Text areas, password fields, number and date inputs, and editable combo boxes support the same option. Use `FloatingLabel("")` to restore the original appearance and placeholder. For a permanent label above the control, use `ui.Field`.

## Updating state and layout

Create the widget tree once, then update existing widgets with methods such as `SetText`, `SetValue`, and `SetSelected`. Each widget belongs to one parent or window. Calling a setter does not invoke user interaction callbacks.

Event callbacks run on the UI thread. When a background goroutine receives data, use `window.Update(func() { ... })` or `app.Post` to update the interface. Call `fego.Run` from `main`. When managing windows with `NewApp`, configure `WhenReady` before starting the application and create windows from that callback.

Layout dimensions use logical pixels. `FillWidth` and `FillHeight` fill their respective axes; `Grow` distributes remaining space along the parent container's main axis. Use `ScrollView` for content larger than the visible area. Keyboard focus automatically scrolls the target widget into view.

Composite widgets such as `Tabs`, `DatePicker`, `NumberInput`, `ComboBox`, and charts expose `.Element` for placement in layouts. Set dimensions with methods such as `.Element.Width(...)`, and keep the original object to update values through its dedicated methods. `Badge` and `Avatar` are static decorations; replace the node to change their content.

Lists, tables, and trees draw only visible rows. Call `Refresh` after changing list contents, and `SetCount` when its row count changes. Use `SetRows` to update table data. These widgets reuse scroll regions where possible to reduce repainting. On Linux the X server retains window pixels, so fego paints only damaged regions through a bounded scratch band instead of keeping a full-window client image.

## Lists with custom rows

Use `ui.List` for fixed-height text rows and `ui.VirtualList` when a row needs its own layout or controls:

```go
list := ui.VirtualList(ui.VirtualListOptions{Count: len(items), Name: func(i int) string {
    return items[i].Name
}}, func(i int) *ui.Element {
    return ui.Row(ui.Text(items[i].Name).Grow(1), ui.Button("Open", func() { open(items[i]) }))
})
list.Fill()
```

The list mounts visible rows and a small buffer around them. Keep durable state in your data model. Use `Key` for stable selection through reordering, `Headers` for pinned sections, and `Reorder` to apply a drag to your data. Shift extends selection and Ctrl or Command toggles rows in multi-select mode. Use `Refresh` to rebuild rows after editing their data.

## Documents, drawing, and video

Run `go run ./examples/studio` for an editor, a three-way merge, animated drawing, charts, and the GPU switch. Use `go run ./examples/studio -video path/to/file.webm` to open the video tab. Desktop playback reads a local file through FFmpeg on PATH and plays the video track. Browser playback uses the browser decoder and supports audio, with a same-origin or CORS-enabled media URL. Call `Play` during a button or other user gesture on the web. Video playback is available on desktop and in the browser.

Use `ui.Editor` for find and replace, fold ranges, and multiple carets. Alt-click adds a caret. Use the gutter chevron to collapse or expand an indented block. Use `ui.MarkdownEditor` to preview changes. `ui.Diff` displays a side-by-side comparison. `ui.Merge` applies independent changes and lets users choose a resolution for each overlap. Its `Text` method reports whether all conflicts are resolved.

Use `ui.Path` with `FillPath` or `StrokePath` in a canvas. Charts use the shadcn Neutral palette and show values on hover or with keyboard selection. `ui.Animate` and `ui.Timeline` run on the UI thread and schedule frames while tracks are active.

GPU presentation defaults to off. Set `WindowOptions.GPU` at creation or call `window.SetGPUEnabled(true)` on the UI thread to enable it. Linux, Windows, and macOS use OpenGL, and the browser uses WebGL 2. `window.GPUActive()` reports whether initialization succeeded. CPU presentation resumes when the hardware path is unavailable. Controls and paths are rasterized in Go. Applications can apply a full-frame GLSL effect with `window.SetFragmentShader` using `frameTexture` and `frameUV`. The desktop OpenGL presenter uploads damaged bands into a retained texture and swaps once per frame. Android uses mutable bitmap tiles and iOS uses Core Animation layers. Both request a frame when content changes.

On the X11 backend, apps that only present pixels can also set `WindowOptions.X11Render` to use the X server for compositing on DRI3 displays. This path retains damage regions without loading an OpenGL driver into the application. Custom fragment shaders require the OpenGL path.

## Text and accessibility

CJK text relies on system fonts for the required glyphs. Text editing offsets use Unicode runes. Full grapheme-cluster editing, complex text shaping, BiDi, and color emoji are not yet supported.

Password fields disable copying and cutting, and accessibility interfaces expose only masked text. On Linux, enable the system accessibility service before starting the application. If you enable a screen reader after the application has started, restart the application.

## Limitations

- Wayland apps can restore window size and maximized state. The compositor controls screen position and activation. Native Wayland windows have no X11 window ID, so X11-only features such as `zenity --attach` require the X11 backend.
- Wayland input methods need compositor support for text-input-v3. On compositors without it, input uses the keyboard layout and compose sequences.
- `CodeEditor` provides text editing and line numbers, without LSP or rich-text WYSIWYG editing.
- Markdown supports common syntax but does not implement all of CommonMark. HTML is displayed as plain text. Links notify the application through a callback and accept only http, https, and mailto.

See [Performance data](benchmarks/README.md) for measurement methods, scenarios, and raw results.
