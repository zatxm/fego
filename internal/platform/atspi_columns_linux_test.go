//go:build linux && !android && (amd64 || arm64)

package platform

import (
	"image"
	"runtime"
	"sync"
	"testing"
	"unsafe"
)

func TestATSPISnapshotColumnsStayImmutable(t *testing.T) {
	if unsafe.Sizeof(atspiBounds{}) != 16 || unsafe.Sizeof(atspiNodeState{}) != 24 {
		t.Fatal("unexpected bounds or state size", unsafe.Sizeof(atspiBounds{}), unsafe.Sizeof(atspiNodeState{}))
	}
	if bytes := unsafe.Sizeof(atspiNodeMeta{}) + unsafe.Sizeof(atspiNodeText{}) + unsafe.Sizeof(atspiBounds{}) + unsafe.Sizeof(atspiNodeState{}); bytes > unsafe.Sizeof(AccessNode{}) {
		t.Fatal("snapshot columns increased per-node retained storage", bytes)
	}
	a := &atspiBridge{}
	nodes := []AccessNode{{ID: 1, Role: "group"}, {ID: 2, Parent: 1, Role: "input", Label: "Name", Value: "before", Bounds: image.Rect(1, 2, 30, 40)}}
	title, bounds, origin := "title", image.Rect(0, 0, 100, 100), image.Point{}
	type snapshot struct {
		tree   *atspiTree
		nodes  []AccessNode
		title  string
		bounds image.Rectangle
		origin image.Point
	}
	var snapshots []snapshot
	changes := []func(){
		func() {},
		func() { nodes[1].Label, nodes[1].Value = "Changed", "after" },
		func() { nodes[1].Bounds = image.Rect(4, 5, 34, 45) },
		func() {
			nodes[1].Disabled, nodes[1].Focused, nodes[1].Checked, nodes[1].Selected = true, true, true, true
			nodes[1].Number, nodes[1].Caret, nodes[1].SelectionStart, nodes[1].SelectionEnd = 4.5, 4, 1, 4
		},
		func() { nodes[1].Role, nodes[1].Min, nodes[1].Max = "slider", 1, 10 },
		func() { title, bounds, origin = "new title", image.Rect(0, 0, 140, 110), image.Pt(-20, 10) },
		func() { nodes[1].Parent = 0 },
	}
	for step, change := range changes {
		prior := a.tree.Load()
		change()
		a.update(title, bounds, origin, nodes)
		current := a.tree.Load()
		if step > 0 && step < 4 && &current.nodes[0] != &prior.nodes[0] {
			t.Fatal("value-only update copied unchanged base nodes")
		}
		if step == 2 && &current.text.chunk(0)[0] != &prior.text.chunk(0)[0] {
			t.Fatal("geometry update copied unchanged text")
		}
		if step == 3 && (&current.text.chunk(0)[0] != &prior.text.chunk(0)[0] || &current.bounds.chunk(0)[0] != &prior.bounds.chunk(0)[0]) {
			t.Fatal("state update copied unchanged columns")
		}
		if step == 4 && &current.nodes[0] == &prior.nodes[0] {
			t.Fatal("metadata update kept stale base nodes")
		}
		snapshots = append(snapshots, snapshot{current, append([]AccessNode(nil), nodes...), title, bounds, origin})
		a.update(title, bounds, origin, nodes)
		if current != a.tree.Load() {
			t.Fatal("unchanged snapshot was replaced")
		}
	}
	clear(nodes)
	for _, snapshot := range snapshots {
		for _, expected := range snapshot.nodes {
			if expected.Parent == 0 {
				expected.Parent = atspiWindow
			}
			if actual, ok := snapshot.tree.node(expected.ID); !ok || actual != expected {
				t.Fatalf("published snapshot changed: actual=%+v expected=%+v", actual, expected)
			}
		}
		root, _ := snapshot.tree.node(0)
		window, _ := snapshot.tree.node(atspiWindow)
		if root.Label != snapshot.title || window.Label != snapshot.title || root.Bounds != snapshot.bounds || window.Bounds != snapshot.bounds || snapshot.tree.origin != snapshot.origin {
			t.Fatal("application/window snapshot changed")
		}
	}
}

func TestATSPISnapshotSingleNodeChunks(t *testing.T) {
	a := &atspiBridge{}
	nodes := make([]AccessNode, 3*atspiChunkSize+1)
	for i := range nodes {
		nodes[i] = AccessNode{ID: uint64(i + 1), Parent: atspiWindow, Role: "input", Value: "before", Bounds: image.Rect(-10, i, 10, i+1)}
	}
	publish := func() *atspiTree {
		a.update("title", image.Rect(0, 0, 400, 300), image.Point{}, nodes)
		return a.tree.Load()
	}
	old := publish()
	// Include both sides of a chunk boundary and the short final chunk.
	for _, index := range []int{atspiChunkSize - 3, atspiChunkSize - 2, len(nodes) - 1, atspiChunkSize - 2} {
		before := nodes[index]
		n := &nodes[index]
		n.Value += "!"
		n.Bounds = n.Bounds.Add(image.Pt(-1, -1))
		n.Focused = !n.Focused
		n.Caret, n.SelectionStart, n.SelectionEnd = -1, 1, 3
		current := publish()
		for k := range 4 {
			changed := k == (index+2)/atspiChunkSize
			if (&current.text.chunk(k)[0] != &old.text.chunk(k)[0]) != changed ||
				(&current.bounds.chunk(k)[0] != &old.bounds.chunk(k)[0]) != changed ||
				(&current.states.chunk(k)[0] != &old.states.chunk(k)[0]) != changed {
				t.Fatalf("incorrect chunk sharing at chunk %d for node %d", k, index)
			}
		}
		if got, ok := old.node(n.ID); !ok || got != before {
			t.Fatalf("old node changed: %+v", got)
		}
		for _, want := range nodes {
			if got, ok := current.node(want.ID); !ok || got != want {
				t.Fatalf("node after partial update: got %+v, want %+v", got, want)
			}
		}
		if current != publish() {
			t.Fatal("unchanged chunked snapshot was replaced")
		}
		old = current
	}

	// Dirty counts are independent per column, and exactly half stays chunked.
	for i := range 3 {
		nodes[i*atspiChunkSize].Label = "changed"
		if i < 2 {
			nodes[i*atspiChunkSize].Checked = true
		}
	}
	bulk := publish()
	if len(bulk.text.flat) != len(nodes)+2 || bulk.text.chunks != nil || bulk.states.flat != nil || len(bulk.states.chunks) != 4 {
		t.Fatal("incorrect bulk update threshold")
	}
	for k := range 4 {
		if &bulk.bounds.chunk(k)[0] != &old.bounds.chunk(k)[0] || (&bulk.states.chunk(k)[0] == &old.states.chunk(k)[0]) != (k >= 2) {
			t.Fatalf("unrelated bulk update copied the wrong chunk %d", k)
		}
	}
	for _, want := range nodes {
		if got, ok := bulk.node(want.ID); !ok || got != want {
			t.Fatalf("node after bulk update: got %+v, want %+v", got, want)
		}
	}
}

func TestATSPISnapshotColumnsConcurrentReaders(t *testing.T) {
	for _, count := range []int{1, 2*atspiChunkSize + 1} {
		testATSPISnapshotReaders(t, count)
	}
}

func testATSPISnapshotReaders(t *testing.T, count int) {
	a := &atspiBridge{}
	nodes := make([]AccessNode, count)
	for i := range nodes {
		nodes[i] = AccessNode{ID: uint64(i + 1), Role: "input", Label: "a", Value: "a", Bounds: image.Rect(0, 0, 10, 10)}
	}
	a.update("title", image.Rect(0, 0, 100, 100), image.Point{}, nodes)
	done := make(chan struct{})
	var readers sync.WaitGroup
	for range 2 {
		readers.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				snapshot := a.tree.Load()
				before, _ := snapshot.node(1)
				runtime.Gosched()
				after, _ := snapshot.node(1)
				if before != after || before.Label != before.Value || before.Bounds.Min.X != int(before.Number) {
					t.Error("reader observed a mixed or mutated snapshot")
					return
				}
			}
		})
	}
	for frame := 1; frame <= 100; frame++ {
		nodes[0].Label = []string{"a", "b"}[frame%2]
		nodes[0].Value = nodes[0].Label
		nodes[0].Number = float64(frame)
		nodes[0].Bounds = image.Rect(frame, 0, frame+10, 10)
		a.update("title", image.Rect(0, 0, 100, 100), image.Point{}, nodes)
	}
	close(done)
	readers.Wait()
}

func TestATSPIPendingNodesShrinkAndRelease(t *testing.T) {
	a := &atspiBridge{}
	bounds := image.Rect(0, 0, 800, 600)
	large := make([]AccessNode, 600)
	for i := range large {
		large[i] = AccessNode{ID: uint64(i + 1), Role: "text", Label: "cell"}
	}
	a.set("title", bounds, image.Point{}, large)
	if cap(a.pending.nodes) < 600 {
		t.Fatalf("pending nodes cap = %d, want >= 600", cap(a.pending.nodes))
	}
	// Shrinking to a small tree must compact pending storage.
	a.set("title", bounds, image.Point{}, large[:4])
	if cap(a.pending.nodes) > 64 || len(a.pending.nodes) != 4 {
		t.Fatalf("shrunk pending nodes len=%d cap=%d", len(a.pending.nodes), cap(a.pending.nodes))
	}
	// Publishing a large pending buffer must release it once committed.
	a.set("title", bounds, image.Point{}, large)
	snap := a.current()
	if len(snap.nodes) != len(large)+2 {
		t.Fatalf("published snapshot nodes = %d", len(snap.nodes))
	}
	if a.pending.nodes != nil {
		t.Fatalf("current() retained large pending buffer cap=%d", cap(a.pending.nodes))
	}
	// No-op stable update must not allocate dirty chunk tracking on the heap.
	allocs := testing.AllocsPerRun(50, func() {
		a.update("title", bounds, image.Point{}, large)
	})
	if allocs != 0 {
		t.Fatalf("no-op stable update allocated %.0f times", allocs)
	}
}
