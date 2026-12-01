//go:build !android

package platform

import (
	"image"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"
)

type trayWatcher struct {
	requests chan dbus.Sender
}

func (w *trayWatcher) RegisterStatusNotifierItem(sender dbus.Sender, path string) *dbus.Error {
	if path != string(sniPath) {
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", nil)
	}
	w.requests <- sender
	return nil
}

func TestTrayDBus(t *testing.T) {
	address := atspiTestBus(t)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", address)
	host, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	w := &trayWatcher{requests: make(chan dbus.Sender, 4)}
	if err := host.Export(w, dbus.ObjectPath(watcherPath), watcher); err != nil {
		t.Fatal(err)
	}
	if _, err := prop.Export(host, dbus.ObjectPath(watcherPath), prop.Map{watcher: {
		"IsStatusNotifierHostRegistered": {Value: true},
	}}); err != nil {
		t.Fatal(err)
	}
	claim := func() {
		t.Helper()
		if reply, err := host.RequestName(watcher, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
			t.Fatalf("claim watcher: %v %v", reply, err)
		}
	}
	click := make(chan int32, 1)
	state := TrayState{Title: "Fego", ToolTip: "Test", Icon: image.NewNRGBA(image.Rect(0, 0, 8, 8)),
		Menu: []MenuItem{{ID: 1, Label: "Open"}, {ID: 2, Label: "Group", Submenu: []MenuItem{{ID: 3, Label: "Checked", Checkable: true, Checked: true}}}},
	}
	tray, err := newLinuxTray(state, func(id int32) { click <- id })
	if err != nil {
		t.Fatal(err)
	}
	defer tray.Close()
	if tray.Available() {
		t.Fatal("tray cannot be available before a watcher exists")
	}
	waitRegistration := func() string {
		t.Helper()
		select {
		case destination := <-w.requests:
			return string(destination)
		case <-time.After(3 * time.Second):
			t.Fatal("tray did not register")
			return ""
		}
	}
	waitAvailable := func(want bool) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for tray.Available() != want && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if tray.Available() != want {
			t.Fatalf("available = %v, want %v", tray.Available(), want)
		}
	}
	claim()
	destination := waitRegistration()
	waitAvailable(true)
	for _, endpoint := range []struct {
		path dbus.ObjectPath
		name string
		impl any
	}{{dbus.ObjectPath(sniPath), sniIface, &linuxItem{tray}}, {dbus.ObjectPath(menuPath), menuIface, &linuxMenu{tray}}} {
		object := host.Object(destination, endpoint.path)
		node, err := introspect.Call(object)
		if err != nil || node.Name != string(endpoint.path) || len(node.Interfaces) != 4 {
			t.Fatalf("introspection for %s: %v, %v", endpoint.path, node, err)
		}
		methods := map[string][]introspect.Method{
			endpoint.name:                  trayMethods(endpoint.impl),
			propsIface:                     trayMethods(&linuxProps{}),
			introspect.IntrospectData.Name: introspect.IntrospectData.Methods,
			introspect.PeerData.Name:       introspect.PeerData.Methods,
		}
		all := atspiTestCall(t, object, propsIface+".GetAll", endpoint.name).Body[0].(map[string]dbus.Variant)
		for _, iface := range node.Interfaces {
			want, exists := methods[iface.Name]
			if !exists || !slices.EqualFunc(iface.Methods, want, func(a, b introspect.Method) bool {
				return a.Name == b.Name && slices.Equal(a.Args, b.Args)
			}) {
				t.Fatalf("method signatures differ for %s", iface.Name)
			}
			delete(methods, iface.Name)
			if iface.Name != endpoint.name {
				continue
			}
			for _, prop := range iface.Properties {
				one := atspiTestCall(t, object, propsIface+".Get", iface.Name, prop.Name).Body[0].(dbus.Variant)
				if prop.Access != "read" || one.Signature().String() != prop.Type || !reflect.DeepEqual(one, all[prop.Name]) {
					t.Fatalf("%s.%s: single and bulk property reads disagree with schema %s", iface.Name, prop.Name, prop.Type)
				}
				delete(all, prop.Name)
			}
			if len(all) != 0 {
				t.Fatalf("properties missing from %s introspection: %v", iface.Name, all)
			}
		}
	}
	menu := host.Object(destination, dbus.ObjectPath(menuPath))
	var rev uint32
	var layout struct {
		ID         int32
		Properties map[string]dbus.Variant
		Children   []dbus.Variant
	}
	if err := atspiTestCall(t, menu, menuIface+".GetLayout", int32(0), int32(-1), []string{}).Store(&rev, &layout); err != nil || rev != 1 || len(layout.Children) != 2 {
		t.Fatalf("unexpected menu layout: rev=%d layout=%+v err=%v", rev, layout, err)
	}
	atspiTestCall(t, menu, menuIface+".Event", int32(3), "clicked", dbus.MakeVariant(""), uint32(0))
	select {
	case id := <-click:
		if id != 3 {
			t.Fatalf("clicked ID = %d", id)
		}
	case <-time.After(time.Second):
		t.Fatal("menu click was not delivered")
	}
	// Struct arrays reach typed method parameters.
	type event struct {
		ID        int32
		Event     string
		Data      dbus.Variant
		Timestamp uint32
	}
	atspiTestCall(t, menu, menuIface+".EventGroup", []event{{1, "hovered", dbus.MakeVariant(""), 0}, {1, "clicked", dbus.MakeVariant(int32(0)), 7}})
	select {
	case id := <-click:
		if id != 1 {
			t.Fatalf("grouped click ID = %d", id)
		}
	case <-time.After(time.Second):
		t.Fatal("grouped menu click was not delivered")
	}
	state.Menu = []MenuItem{{ID: 4, Label: "Öffnen"}}
	if err := tray.Update(state); err != nil {
		t.Fatal(err)
	}
	var label dbus.Variant
	if err := atspiTestCall(t, menu, menuIface+".GetProperty", int32(4), "label").Store(&label); err != nil || label.Value() != "Öffnen" {
		t.Fatalf("updated label=%v err=%v", label, err)
	}
	if _, err := host.ReleaseName(watcher); err != nil {
		t.Fatal(err)
	}
	waitAvailable(false)
	claim()
	if got := waitRegistration(); got != destination {
		t.Fatalf("registered a different tray: %q", got)
	}
	waitAvailable(true)
}

func BenchmarkTrayGetTitle(b *testing.B) {
	p := &linuxProps{&linuxTray{state: TrayState{Title: "Fego"}}, sniIface}
	b.ReportAllocs()
	for b.Loop() {
		if value, err := p.Get(sniIface, "Title"); err != nil || value.value != "Fego" {
			b.Fatal(value, err)
		}
	}
}

// trayMethods lists the D-Bus signatures the built-in dispatcher serves for obj.
func trayMethods(obj any) []introspect.Method {
	var methods []introspect.Method
	t := reflect.TypeOf(obj)
	for i := range t.NumMethod() {
		m := t.Method(i)
		method := introspect.Method{Name: m.Name}
		for j := 1; j < m.Type.NumIn(); j++ {
			if p := m.Type.In(j); p != dbusMessageType {
				method.Args = append(method.Args, introspect.Arg{Type: dbusSignatureOf(p), Direction: "in"})
			}
		}
		for j := range m.Type.NumOut() {
			if p := m.Type.Out(j); p != dbusErrorType {
				method.Args = append(method.Args, introspect.Arg{Type: dbusSignatureOf(p), Direction: "out"})
			}
		}
		methods = append(methods, method)
	}
	return methods
}
