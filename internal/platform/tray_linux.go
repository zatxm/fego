//go:build !android

package platform

import (
	_ "embed"
	"errors"
	"image"
	"os"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	sniPath     dbusPath = "/StatusNotifierItem"
	menuPath    dbusPath = "/Menu"
	sniIface             = "org.kde.StatusNotifierItem"
	menuIface            = "com.canonical.dbusmenu"
	propsIface           = "org.freedesktop.DBus.Properties"
	watcher              = "org.kde.StatusNotifierWatcher"
	watcherPath dbusPath = "/StatusNotifierWatcher"
)

// The tray interfaces are fixed. Serving their descriptions directly avoids
// deriving and marshaling the same XML for every tray.
//
//go:embed tray_item.xml
var itemSchema string

//go:embed tray_menu.xml
var menuSchema string

type traySchema string

func (s traySchema) Introspect() (string, *dbusError) { return string(s), nil }

type linuxPixmap struct {
	Width, Height int32
	ARGB          []byte
}

type linuxToolTip struct {
	Icon        string
	Pixmaps     []linuxPixmap
	Title, Body string
}

type linuxTray struct {
	conn      *dbusConn
	click     func(int32)
	available atomic.Bool
	mu        sync.RWMutex
	state     TrayState
	pixmap    []linuxPixmap
	revision  uint32
	// Signals only set these and wake watch, so the reader never blocks
	// and no signal is lost while a registration call is in progress.
	reregister, recheck atomic.Bool
	wake                chan struct{}
	done                chan struct{}
	closeOnce           sync.Once
}

func sniPixmap(icon *image.NRGBA) []linuxPixmap {
	argb := make([]byte, len(icon.Pix))
	for i := 0; i < len(argb); i += 4 {
		copy(argb[i+1:i+4], icon.Pix[i:i+3])
		argb[i] = icon.Pix[i+3]
	}
	b := icon.Bounds()
	return []linuxPixmap{{int32(b.Dx()), int32(b.Dy()), argb}}
}

func (b *xBackend) NewTray(s TrayState, click func(int32)) (Tray, error) {
	return newLinuxTray(s, click)
}

// traySessionBus finds the session bus like other clients, without
// launching one: a new bus would have no tray host.
func traySessionBus() string {
	if address := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); address != "" {
		return address
	}
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = "/run/user/" + strconv.Itoa(os.Getuid())
	}
	if _, err := os.Stat(dir + "/bus"); err != nil {
		return ""
	}
	return "unix:path=" + dir + "/bus"
}

func newLinuxTray(s TrayState, click func(int32)) (*linuxTray, error) {
	address := traySessionBus()
	if address == "" {
		return nil, errors.New("dbus: no session bus")
	}
	conn, err := dbusConnect(address)
	if err != nil {
		return nil, err
	}
	t := &linuxTray{conn: conn, click: click, state: s, pixmap: sniPixmap(s.Icon), revision: 1,
		wake: make(chan struct{}, 1), done: make(chan struct{})}
	ok := false
	defer func() {
		if !ok {
			t.Close()
		}
	}()
	conn.ExportPath(sniPath, map[string]any{sniIface: &linuxItem{t}, propsIface: &linuxProps{t, sniIface},
		"org.freedesktop.DBus.Introspectable": traySchema(itemSchema)})
	conn.ExportPath(menuPath, map[string]any{menuIface: &linuxMenu{t}, propsIface: &linuxProps{t, menuIface},
		"org.freedesktop.DBus.Introspectable": traySchema(menuSchema)})
	onSignal := func(m *dbusMessage) {
		switch m.iface + "." + m.member {
		case "org.freedesktop.DBus.NameOwnerChanged":
			t.reregister.Store(true)
		case watcher + ".StatusNotifierHostRegistered", watcher + ".StatusNotifierHostUnregistered":
			t.recheck.Store(true)
		default:
			return
		}
		select {
		case t.wake <- struct{}{}:
		default:
		}
	}
	conn.onSignal.Store(&onSignal)
	if err := conn.AddMatch("type='signal',interface='org.freedesktop.DBus',member='NameOwnerChanged',arg0='" + watcher + "'"); err != nil {
		return nil, err
	}
	if err := conn.AddMatch("type='signal',path='" + string(watcherPath) + "',interface='" + watcher + "'"); err != nil {
		return nil, err
	}
	t.register()
	ok = true
	go t.watch()
	return t, nil
}

func (t *linuxTray) register() {
	t.available.Store(false)
	// A leading slash registers this path under the caller's unique bus name.
	if _, err := t.conn.call(time.Second, watcher, watcherPath, watcher, "RegisterStatusNotifierItem", 0, string(sniPath)); err == nil {
		t.available.Store(t.hasHost())
	}
}

func (t *linuxTray) hasHost() bool {
	reply, err := t.conn.call(time.Second, watcher, watcherPath, propsIface, "Get", 0, watcher, "IsStatusNotifierHostRegistered")
	if err != nil || len(reply) != 1 {
		return false
	}
	host, ok := reply[0].(dbusVariant)
	return ok && host.value == true
}

func (t *linuxTray) watch() {
	defer t.available.Store(false)
	for {
		select {
		case <-t.done:
			return
		case <-t.wake:
		}
		if t.reregister.Swap(false) {
			t.recheck.Store(false)
			t.register()
		} else if t.recheck.Swap(false) {
			t.available.Store(t.hasHost())
		}
	}
}

func (t *linuxTray) Available() bool { return t.available.Load() }
func (t *linuxTray) Close() {
	t.closeOnce.Do(func() { close(t.done) })
	t.conn.Close()
	t.available.Store(false)
}

func (t *linuxTray) Update(s TrayState) error {
	t.mu.Lock()
	changedIcon := s.Icon != t.state.Icon
	changedTip := s.ToolTip != t.state.ToolTip
	changedMenu := !reflect.DeepEqual(s.Menu, t.state.Menu)
	if changedIcon {
		t.pixmap = sniPixmap(s.Icon)
	}
	if changedMenu {
		t.revision++
	}
	t.state = s
	revision := t.revision
	t.mu.Unlock()
	if changedIcon {
		t.conn.Emit(sniPath, sniIface, "NewIcon")
	}
	if changedTip {
		t.conn.Emit(sniPath, sniIface, "NewToolTip")
	}
	if changedMenu {
		t.conn.Emit(menuPath, menuIface, "LayoutUpdated", revision, int32(0))
	}
	return nil
}

type linuxProps struct {
	t     *linuxTray
	iface string
}

var itemPropertyNames = [...]string{"Category", "Id", "Title", "Status", "WindowId", "IconPixmap", "IconName", "Menu", "ItemIsMenu", "ToolTip"}
var menuPropertyNames = [...]string{"Version", "TextDirection", "Status", "IconThemePath"}

func (p *linuxProps) GetAll(iface string) (map[string]dbusVariant, *dbusError) {
	if iface != p.iface {
		return nil, &dbusError{"org.freedesktop.DBus.Error.UnknownInterface", iface}
	}
	names := itemPropertyNames[:]
	if iface == menuIface {
		names = menuPropertyNames[:]
	}
	p.t.mu.RLock()
	defer p.t.mu.RUnlock()
	out := make(map[string]dbusVariant, len(names))
	for _, name := range names {
		out[name] = dbusMakeVariant(p.value(name))
	}
	return out, nil
}

// value reads one property under the caller's read lock.
func (p *linuxProps) value(name string) any {
	if p.iface == menuIface {
		switch name {
		case "Version":
			return uint32(3)
		case "TextDirection":
			return "ltr"
		case "Status":
			return "normal"
		case "IconThemePath":
			return []string{}
		}
		return nil
	}
	s := &p.t.state
	switch name {
	case "Category":
		return "ApplicationStatus"
	case "Id":
		return s.ID
	case "Title":
		return s.Title
	case "Status":
		return "Active"
	case "WindowId":
		return uint32(0)
	case "IconPixmap":
		return p.t.pixmap
	case "IconName":
		return ""
	case "Menu":
		return menuPath
	case "ItemIsMenu":
		return !s.HasActivation && len(s.Menu) > 0
	case "ToolTip":
		return linuxToolTip{"", nil, s.ToolTip, ""}
	}
	return nil
}

func variants(values map[string]any) map[string]dbusVariant {
	out := make(map[string]dbusVariant, len(values))
	for key, value := range values {
		out[key] = dbusMakeVariant(value)
	}
	return out
}

func (p *linuxProps) Get(iface, name string) (dbusVariant, *dbusError) {
	if iface != p.iface {
		return dbusVariant{}, &dbusError{"org.freedesktop.DBus.Error.UnknownInterface", iface}
	}
	p.t.mu.RLock()
	value := p.value(name)
	p.t.mu.RUnlock()
	if value != nil {
		return dbusMakeVariant(value), nil
	}
	return dbusVariant{}, &dbusError{"org.freedesktop.DBus.Error.UnknownProperty", name}
}

func (p *linuxProps) Set(_, name string, _ dbusVariant) *dbusError {
	return &dbusError{"org.freedesktop.DBus.Error.PropertyReadOnly", name}
}

type linuxItem struct{ t *linuxTray }

func (i *linuxItem) Activate(_, _ int32) *dbusError        { i.t.click(0); return nil }
func (*linuxItem) SecondaryActivate(_, _ int32) *dbusError { return nil }
func (*linuxItem) ContextMenu(_, _ int32) *dbusError       { return nil }
func (*linuxItem) Scroll(_ int32, _ string) *dbusError     { return nil }

type linuxMenu struct{ t *linuxTray }

type menuLayout struct {
	ID         int32
	Properties map[string]dbusVariant
	Children   []dbusVariant
}
type menuProperties struct {
	ID         int32
	Properties map[string]dbusVariant
}
type menuEvent struct {
	ID        int32
	Event     string
	Data      dbusVariant
	Timestamp uint32
}

func menuEntry(item MenuItem, names []string) map[string]dbusVariant {
	values := map[string]any{"label": item.Label, "enabled": !item.Disabled, "visible": true}
	if item.Separator {
		values["type"] = "separator"
	}
	if item.ID == 0 || len(item.Submenu) > 0 {
		values["children-display"] = "submenu"
	}
	if item.Checkable {
		values["toggle-type"] = "checkmark"
		var state int32
		if item.Checked {
			state = 1
		}
		values["toggle-state"] = state
	}
	if len(names) == 0 {
		return variants(values)
	}
	out := make(map[string]dbusVariant)
	for _, key := range names {
		if value, ok := values[key]; ok {
			out[key] = dbusMakeVariant(value)
		}
	}
	return out
}

func findMenu(id int32, items []MenuItem) (MenuItem, bool) {
	for _, item := range items {
		if item.ID == id {
			return item, true
		}
		if sub, ok := findMenu(id, item.Submenu); ok {
			return sub, true
		}
	}
	return MenuItem{}, false
}

func (m *linuxMenu) root(id int32) (MenuItem, uint32, bool) {
	m.t.mu.RLock()
	defer m.t.mu.RUnlock()
	if id == 0 {
		return MenuItem{Submenu: m.t.state.Menu}, m.t.revision, true
	}
	item, ok := findMenu(id, m.t.state.Menu)
	return item, m.t.revision, ok
}

func buildMenuLayout(item MenuItem, depth int32, names []string) menuLayout {
	layout := menuLayout{ID: item.ID, Properties: menuEntry(item, names)}
	if depth != 0 {
		for _, child := range item.Submenu {
			layout.Children = append(layout.Children, dbusMakeVariant(buildMenuLayout(child, depth-1, names)))
		}
	}
	return layout
}

func (m *linuxMenu) GetLayout(id, depth int32, names []string) (uint32, menuLayout, *dbusError) {
	item, rev, ok := m.root(id)
	if !ok {
		return 0, menuLayout{}, invalidMenuItem()
	}
	return rev, buildMenuLayout(item, depth, names), nil
}

func (m *linuxMenu) GetGroupProperties(ids []int32, names []string) ([]menuProperties, *dbusError) {
	root, _, _ := m.root(0)
	var props []menuProperties
	var add func(MenuItem)
	add = func(item MenuItem) {
		props = append(props, menuProperties{item.ID, menuEntry(item, names)})
		if len(ids) == 0 {
			for _, sub := range item.Submenu {
				add(sub)
			}
		}
	}
	if len(ids) == 0 {
		add(root)
	}
	for _, id := range ids {
		if id == 0 {
			add(root)
		} else if item, ok := findMenu(id, root.Submenu); ok {
			add(item)
		}
	}
	return props, nil
}

func (m *linuxMenu) GetProperty(id int32, name string) (dbusVariant, *dbusError) {
	if item, _, ok := m.root(id); ok {
		if v, ok := menuEntry(item, []string{name})[name]; ok {
			return v, nil
		}
	}
	return dbusVariant{}, invalidMenuItem()
}

func (m *linuxMenu) Event(id int32, event string, _ dbusVariant, _ uint32) *dbusError {
	item, _, ok := m.root(id)
	if !ok {
		return invalidMenuItem()
	}
	if event == "clicked" && id != 0 && !item.Disabled && !item.Separator && len(item.Submenu) == 0 {
		m.t.click(id)
	}
	return nil
}
func (m *linuxMenu) EventGroup(events []menuEvent) ([]int32, *dbusError) {
	var failed []int32
	for _, event := range events {
		if m.Event(event.ID, event.Event, event.Data, event.Timestamp) != nil {
			failed = append(failed, event.ID)
		}
	}
	return failed, nil
}
func (m *linuxMenu) AboutToShow(id int32) (bool, *dbusError) {
	if _, _, ok := m.root(id); !ok {
		return false, invalidMenuItem()
	}
	return false, nil
}
func (m *linuxMenu) AboutToShowGroup(ids []int32) ([]int32, []int32, *dbusError) {
	var failed []int32
	for _, id := range ids {
		if _, _, ok := m.root(id); !ok {
			failed = append(failed, id)
		}
	}
	return nil, failed, nil
}
func invalidMenuItem() *dbusError {
	return &dbusError{"org.freedesktop.DBus.Error.InvalidArgs", "Unknown menu item or property"}
}
