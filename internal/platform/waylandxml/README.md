# Wayland protocol sources

`wayland.xml` comes from Wayland 1.24.0. The extension XML files come from wayland-protocols 1.45. Each XML file includes its upstream license. The tablet definitions supply the types referenced by the cursor-shape protocol.

Regenerate the libwayland metadata from these files with `go generate ./internal/platform`.
