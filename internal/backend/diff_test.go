package backend

import (
	"fmt"
	"strings"
	"testing"
)

func diffTestTextNode(id int, label string, bounds [4]int) UINode {
	return UINode{ID: id, Type: "Text", Label: label, Bounds: bounds}
}

func diffTestBtnNode(id int, label, rid string, bounds [4]int) UINode {
	return UINode{ID: id, Type: "Btn", Label: label, ResourceID: rid, Bounds: bounds, Clickable: true}
}

func diffTestInputNode(id int, label, rid string, bounds [4]int) UINode {
	return UINode{ID: id, Type: "Input", Label: label, ResourceID: rid, Bounds: bounds, Editable: true}
}

// diffTestSnapshot builds a ScreenSnapshot with PurifyUITree-like text for the given nodes.
func diffTestSnapshot(pkg, activity string, nodes []UINode) ScreenSnapshot {
	var sb strings.Builder
	fmt.Fprintf(&sb, "App: %s (1080x2400, %d nodes, ~%d tok)", pkg, len(nodes), 16+len(nodes)*8)
	for _, n := range nodes {
		fmt.Fprintf(&sb, "\n[%d] %s", n.ID, n.Type)
		if n.Label != "" {
			fmt.Fprintf(&sb, " %q", n.Label)
		}
	}
	return ScreenSnapshot{Package: pkg, Activity: activity, Nodes: nodes, Text: sb.String()}
}

func TestScreenDifferFirstFrameFull(t *testing.T) {
	nodes := []UINode{
		diffTestTextNode(1, "首页", [4]int{0, 0, 200, 80}),
		diffTestBtnNode(2, "搜索", "search_btn", [4]int{900, 100, 1080, 180}),
	}
	snap := diffTestSnapshot("com.demo", ".MainActivity", nodes)
	d := NewScreenDiffer()
	res := d.Update(0, snap)
	if !res.Full || res.Mode != ScreenDiffModeFull {
		t.Fatalf("first frame must be full: %+v", res)
	}
	if res.Reason != "first_frame" {
		t.Fatalf("first frame Reason = %q, want first_frame", res.Reason)
	}
	if res.Text != snap.Text {
		t.Fatalf("first frame Text must equal snapshot.Text\n got: %q\nwant: %q", res.Text, snap.Text)
	}
	if res.NoChange {
		t.Fatalf("first frame must not report NoChange")
	}
	// Counts are still computed for full results: against an empty frame all nodes are added.
	if res.Added != 2 || res.Removed != 0 || res.Modified != 0 || res.Changed != 2 || res.Total != 2 {
		t.Fatalf("unexpected first-frame counts: %+v", res)
	}

	// First frame for an empty display is still full; Total is clamped to at least 1.
	empty := diffTestSnapshot("com.empty", "", nil)
	res = NewScreenDiffer().Update(7, empty)
	if !res.Full || res.Mode != ScreenDiffModeFull || res.Reason != "first_frame" || res.Text != empty.Text {
		t.Fatalf("empty first frame must be full with snapshot text: %+v", res)
	}
	if res.Total != 1 || res.Changed != 0 || res.Added != 0 || res.Removed != 0 || res.Modified != 0 || res.NoChange {
		t.Fatalf("unexpected empty first-frame counts: %+v", res)
	}
}

func TestScreenDifferIncrementalAddModifyRemove(t *testing.T) {
	prevNodes := []UINode{
		diffTestTextNode(1, "首页", [4]int{0, 0, 200, 80}),
		diffTestInputNode(2, "", "search", [4]int{0, 100, 900, 180}),
		diffTestBtnNode(3, "搜索", "search_btn", [4]int{900, 100, 1080, 180}),
		diffTestTextNode(4, "旧公告", [4]int{0, 300, 1080, 360}),
		diffTestBtnNode(5, "删除", "delete_btn", [4]int{0, 400, 200, 460}),
		{ID: 6, Type: "Img", Label: "banner", ResourceID: "banner", Bounds: [4]int{0, 500, 1080, 700}},
		diffTestBtnNode(7, "消息", "tab_msg", [4]int{0, 2200, 360, 2300}),
		diffTestBtnNode(8, "我的", "tab_me", [4]int{720, 2200, 1080, 2300}),
	}
	// Current frame: a new node is inserted first (shifting every following ID), the search
	// input is modified and moved (matched by ResourceID), the announcement text changes in
	// place (matched spatially), the delete button keeps its ResourceID despite a new ID, and
	// the banner image is removed. 1 added + 2 modified + 1 removed = 4 changed of 8 nodes:
	// exactly 50%, which must stay an incremental diff (threshold is strictly > 0.5).
	curNodes := []UINode{
		diffTestBtnNode(1, "跳过", "skip_btn", [4]int{900, 1800, 1080, 1860}),
		diffTestTextNode(2, "首页", [4]int{0, 0, 200, 80}),
		diffTestInputNode(3, "耳机", "search", [4]int{0, 1000, 900, 1080}),
		diffTestBtnNode(4, "搜索", "search_btn", [4]int{900, 100, 1080, 180}),
		diffTestTextNode(5, "新公告", [4]int{0, 300, 1080, 360}),
		diffTestBtnNode(6, "删除", "delete_btn", [4]int{0, 400, 200, 460}),
		diffTestBtnNode(7, "消息", "tab_msg", [4]int{0, 2200, 360, 2300}),
		diffTestBtnNode(8, "我的", "tab_me", [4]int{720, 2200, 1080, 2300}),
	}
	prev := diffTestSnapshot("com.demo", ".Main", prevNodes)
	cur := diffTestSnapshot("com.demo", ".Main", curNodes)

	d := NewScreenDiffer()
	if res := d.Update(0, prev); !res.Full {
		t.Fatalf("first frame must be full: %+v", res)
	}
	res := d.Update(0, cur)

	wantText := strings.Join([]string{
		"ScreenDiff: diff (+1 added, ~2 changed, -1 removed; 8 nodes)",
		`+ [1] Btn "跳过" (click)`,
		`~ [3] Input "耳机" (edit) (was: "")`,
		`~ [5] Text "新公告" (was: "旧公告")`,
		`- [6] Img "banner"`,
	}, "\n")
	if res.Text != wantText {
		t.Fatalf("unexpected incremental diff text\n got:\n%s\nwant:\n%s", res.Text, wantText)
	}
	if res.Mode != ScreenDiffModeDiff || res.Full || res.NoChange || res.Reason != "" {
		t.Fatalf("unexpected incremental metadata: %+v", res)
	}
	if res.Added != 1 || res.Removed != 1 || res.Modified != 2 || res.Changed != 4 || res.Total != 8 {
		t.Fatalf("unexpected incremental counts: %+v", res)
	}
	// Only +, ~, - lines follow the header: unchanged nodes (首页, 搜索, 删除, 消息, 我的)
	// must not be re-emitted.
	if lines := strings.Split(res.Text, "\n"); len(lines) != 5 {
		t.Fatalf("expected header + 4 incremental lines, got %d lines:\n%s", len(lines), res.Text)
	}
	for _, hidden := range []string{`[2] Text "首页"`, `[4] Btn "搜索"`, `[7] Btn "消息"`, `[8] Btn "我的"`} {
		if strings.Contains(res.Text, hidden) {
			t.Fatalf("unchanged node %s must be omitted from incremental diff:\n%s", hidden, res.Text)
		}
	}
	// A second identical update is a concise no-change diff.
	res = d.Update(0, cur)
	if res.NoChange != true || res.Mode != ScreenDiffModeDiff || res.Full || res.Text != "ScreenDiff: no changes (8 nodes)" ||
		res.Added != 0 || res.Removed != 0 || res.Modified != 0 || res.Changed != 0 || res.Total != 8 {
		t.Fatalf("expected concise no-change result, got %+v", res)
	}
}

func TestScreenDifferNoChange(t *testing.T) {
	nodes := []UINode{
		diffTestTextNode(1, "首页", [4]int{0, 0, 200, 80}),
		diffTestBtnNode(2, "搜索", "search_btn", [4]int{900, 100, 1080, 180}),
		diffTestBtnNode(3, "我的", "tab_me", [4]int{720, 2200, 1080, 2300}),
	}
	snap := diffTestSnapshot("com.demo", ".Main", nodes)
	d := NewScreenDiffer()
	if res := d.Update(0, snap); !res.Full {
		t.Fatalf("first frame must be full: %+v", res)
	}
	res := d.Update(0, snap)
	if res.Mode != ScreenDiffModeDiff || res.Full || !res.NoChange {
		t.Fatalf("second identical frame must be a no-change diff: %+v", res)
	}
	if res.Text != "ScreenDiff: no changes (3 nodes)" {
		t.Fatalf("unexpected no-change text: %q", res.Text)
	}
	if res.Added != 0 || res.Removed != 0 || res.Modified != 0 || res.Changed != 0 || res.Total != 3 || res.Reason != "" {
		t.Fatalf("unexpected no-change counts: %+v", res)
	}

	// Matching ignores node IDs (they are positional): same content renumbered is still no change.
	renumbered := make([]UINode, len(nodes))
	copy(renumbered, nodes)
	for i := range renumbered {
		renumbered[i].ID += 100
	}
	res = d.Update(0, diffTestSnapshot("com.demo", ".Main", renumbered))
	if !res.NoChange || res.Text != "ScreenDiff: no changes (3 nodes)" || res.Changed != 0 {
		t.Fatalf("same content with shifted IDs should be no change, got %+v", res)
	}
	// The previous snapshot now has the new IDs; removing the first node reports that ID.
	withoutFirst := []UINode{
		{ID: 102, Type: "Btn", Label: "搜索", ResourceID: "search_btn", Bounds: [4]int{900, 100, 1080, 180}, Clickable: true},
		{ID: 103, Type: "Btn", Label: "我的", ResourceID: "tab_me", Bounds: [4]int{720, 2200, 1080, 2300}, Clickable: true},
	}
	res = d.Update(0, diffTestSnapshot("com.demo", ".Main", withoutFirst))
	if res.NoChange || res.Mode != ScreenDiffModeDiff || res.Removed != 1 || res.Modified != 0 || res.Added != 0 || res.Changed != 1 || res.Total != 3 {
		t.Fatalf("expected one removal after renumbered previous frame: %+v", res)
	}
	if !strings.Contains(res.Text, "\n- [101] Text \"首页\"") {
		t.Fatalf("removed line should use previous node ID 101:\n%s", res.Text)
	}
}

func TestScreenDifferFullOnPackageOrActivityChange(t *testing.T) {
	nodes := []UINode{
		diffTestTextNode(1, "首页", [4]int{0, 0, 200, 80}),
		diffTestBtnNode(2, "搜索", "search_btn", [4]int{900, 100, 1080, 180}),
	}
	snapA := diffTestSnapshot("com.app.a", ".MainActivity", nodes)
	snapB := diffTestSnapshot("com.app.b", ".MainActivity", nodes)
	snapB.Text = "App B full tree text"

	d := NewScreenDiffer()
	if res := d.Update(0, snapA); !res.Full || res.Reason != "first_frame" {
		t.Fatalf("first frame must be full/first_frame: %+v", res)
	}
	if res := d.Update(0, snapA); res.Full || !res.NoChange {
		t.Fatalf("same package/activity/nodes must be no-change diff: %+v", res)
	}

	pkgChanged := snapA
	pkgChanged.Package = "com.app.b"
	pkgChanged.Text = "Package changed full tree"
	res := d.Update(0, pkgChanged)
	if !res.Full || res.Mode != ScreenDiffModeFull || res.Reason != "package_changed" || res.Text != pkgChanged.Text || res.NoChange {
		t.Fatalf("package change must force full with snapshot text: %+v", res)
	}
	// Nodes are identical, so the computed change counters are zero even though Full=true.
	if res.Added != 0 || res.Removed != 0 || res.Modified != 0 || res.Changed != 0 || res.Total != 2 {
		t.Fatalf("unexpected counts for package-only change: %+v", res)
	}

	// The full result still becomes the new previous frame.
	if res := d.Update(0, pkgChanged); res.Full || !res.NoChange {
		t.Fatalf("repeat of package-changed frame must be no-change diff: %+v", res)
	}

	actChanged := pkgChanged
	actChanged.Activity = ".DetailActivity"
	actChanged.Text = "Activity changed full tree"
	res = d.Update(0, actChanged)
	if !res.Full || res.Mode != ScreenDiffModeFull || res.Reason != "activity_changed" || res.Text != actChanged.Text || res.NoChange {
		t.Fatalf("activity change must force full with snapshot text: %+v", res)
	}

	cleared := actChanged
	cleared.Activity = ""
	cleared.Text = "Activity cleared full tree"
	res = d.Update(0, cleared)
	if !res.Full || res.Reason != "activity_changed" || res.Text != cleared.Text {
		t.Fatalf("clearing activity must force full: %+v", res)
	}

	// Another display/package is tracked independently: its first frame is first_frame, not
	// a package change against display 0's previous package.
	res = d.Update(1, snapB)
	if !res.Full || res.Reason != "first_frame" || res.Text != snapB.Text {
		t.Fatalf("display 1 first frame must be full/first_frame: %+v", res)
	}
}

func TestScreenDifferFullOverThreshold(t *testing.T) {
	// 2 nodes replaced by 2 unrelated nodes: changed = 2 added + 2 removed = 4, total = 2.
	prev := diffTestSnapshot("com.demo", ".Main", []UINode{
		diffTestTextNode(1, "A", [4]int{0, 0, 100, 50}),
		diffTestTextNode(2, "B", [4]int{0, 60, 100, 110}),
	})
	cur := diffTestSnapshot("com.demo", ".Main", []UINode{
		diffTestBtnNode(1, "C", "", [4]int{500, 500, 600, 550}),
		diffTestBtnNode(2, "D", "", [4]int{500, 560, 600, 610}),
	})
	d := NewScreenDiffer()
	d.Update(0, prev)
	res := d.Update(0, cur)
	if !res.Full || res.Mode != ScreenDiffModeFull || res.Reason != "change_ratio" {
		t.Fatalf("changed/total > 0.5 must force full with reason change_ratio: %+v", res)
	}
	if res.Text != cur.Text {
		t.Fatalf("full result Text must equal snapshot.Text\n got: %q\nwant: %q", res.Text, cur.Text)
	}
	if res.NoChange || res.Added != 2 || res.Removed != 2 || res.Modified != 0 || res.Changed != 4 || res.Total != 2 {
		t.Fatalf("unexpected threshold counts: %+v", res)
	}
	if strings.Contains(res.Text, "ScreenDiff:") {
		t.Fatalf("full result must return the snapshot text, not incremental lines: %q", res.Text)
	}

	// Three modified nodes out of five: changed/total = 0.6 > 0.5 -> full, counts known.
	mk := func(labels [5]string) ScreenSnapshot {
		nodes := make([]UINode, 5)
		for i := range nodes {
			nodes[i] = diffTestBtnNode(i+1, labels[i], fmt.Sprintf("btn_%d", i+1), [4]int{i * 120, 0, i*120 + 100, 60})
		}
		return diffTestSnapshot("com.demo", ".Main", nodes)
	}
	p5 := mk([5]string{"A", "B", "C", "D", "E"})
	c5 := mk([5]string{"A2", "B2", "C2", "D", "E"})
	d = NewScreenDiffer()
	d.Update(0, p5)
	res = d.Update(0, c5)
	if !res.Full || res.Mode != ScreenDiffModeFull || res.Reason != "change_ratio" || res.Text != c5.Text {
		t.Fatalf("3/5 modified must force full: %+v", res)
	}
	if res.Added != 0 || res.Removed != 0 || res.Modified != 3 || res.Changed != 3 || res.Total != 5 {
		t.Fatalf("unexpected 3/5 counts: %+v", res)
	}

	// Below the threshold: 2 modified of 5 nodes (ratio 0.4) stays incremental.
	p4 := mk([5]string{"A", "B", "C", "D", "E"})
	q4 := mk([5]string{"A", "B", "C2", "D2", "E"})
	d = NewScreenDiffer()
	d.Update(0, p4)
	res = d.Update(0, q4)
	if res.Full || res.Mode != ScreenDiffModeDiff || res.NoChange || res.Modified != 2 || res.Changed != 2 || res.Total != 5 {
		t.Fatalf("2 modified of 5 (ratio 0.4) must stay incremental: %+v", res)
	}

	// Total is at least 1: from an empty frame to one node is changed/total = 1/1 -> full.
	d = NewScreenDiffer()
	d.Update(0, diffTestSnapshot("com.demo", ".Empty", nil))
	one := diffTestSnapshot("com.demo", ".Empty", []UINode{diffTestTextNode(1, "Only", [4]int{0, 0, 100, 50})})
	res = d.Update(0, one)
	if !res.Full || res.Reason != "change_ratio" || res.Text != one.Text || res.Total != 1 || res.Changed != 1 {
		t.Fatalf("empty->one node must be full via change_ratio with Total=1: %+v", res)
	}
}

func TestScreenDifferPerDisplayAndReset(t *testing.T) {
	nodesA := []UINode{
		diffTestTextNode(1, "A首页", [4]int{0, 0, 200, 80}),
		diffTestBtnNode(2, "A按钮", "a_btn", [4]int{0, 100, 200, 160}),
	}
	nodesA2 := []UINode{
		diffTestTextNode(1, "A首页", [4]int{0, 0, 200, 80}),
		diffTestBtnNode(2, "A按钮2", "a_btn", [4]int{0, 100, 200, 160}),
	}
	snapA := diffTestSnapshot("com.a", ".A", nodesA)
	snapA2 := diffTestSnapshot("com.a", ".A", nodesA2)
	// Display 1 starts with content identical to display 0's previous frame; per-display state
	// must still treat it as its own first frame.
	snapB := diffTestSnapshot("com.a", ".A", nodesA)

	d := NewScreenDiffer()
	if res := d.Update(0, snapA); !res.Full || res.Reason != "first_frame" {
		t.Fatalf("display 0 first frame should be full: %+v", res)
	}
	if res := d.Update(1, snapB); !res.Full || res.Reason != "first_frame" {
		t.Fatalf("display 1 first frame should be full: %+v", res)
	}
	if res := d.Update(0, snapA2); res.Full || res.NoChange || res.Modified != 1 || res.Changed != 1 || res.Total != 2 {
		t.Fatalf("display 0 second frame should be incremental: %+v", res)
	}
	if res := d.Update(1, snapB); res.Full || !res.NoChange {
		t.Fatalf("display 1 unaffected by display 0 changes, expected no-change: %+v", res)
	}

	// Reset(display 0) only forgets display 0.
	d.Reset(0)
	res := d.Update(0, snapA2)
	if !res.Full || res.Reason != "first_frame" || res.Text != snapA2.Text {
		t.Fatalf("display 0 after Reset must be first_frame full: %+v", res)
	}
	if res := d.Update(1, snapB); res.Full || !res.NoChange {
		t.Fatalf("display 1 must survive Reset(0): %+v", res)
	}
	// Resetting an unknown display is a no-op.
	d.Reset(42)
	if res := d.Update(1, snapB); res.Full || !res.NoChange {
		t.Fatalf("Reset(unknown) must not disturb display 1: %+v", res)
	}

	d.ResetAll()
	for _, disp := range []int{0, 1} {
		snap := snapA2
		if disp == 1 {
			snap = snapB
		}
		res := d.Update(disp, snap)
		if !res.Full || res.Reason != "first_frame" || res.Text != snap.Text {
			t.Fatalf("display %d after ResetAll must be first_frame full: %+v", disp, res)
		}
	}
}

func TestScreenDifferClonesSnapshotNodes(t *testing.T) {
	nodes := []UINode{
		diffTestTextNode(1, "原标题", [4]int{0, 0, 300, 60}),
		diffTestTextNode(2, "固定A", [4]int{0, 300, 300, 360}),
		diffTestTextNode(3, "固定B", [4]int{0, 400, 300, 460}),
		diffTestTextNode(4, "固定C", [4]int{0, 500, 300, 560}),
	}
	snap := diffTestSnapshot("com.demo", ".Main", nodes)
	d := NewScreenDiffer()
	if res := d.Update(0, snap); !res.Full {
		t.Fatalf("first frame must be full: %+v", res)
	}
	// Mutating the caller's backing array must not rewrite the stored previous snapshot.
	nodes[0].Label = "新标题"
	res := d.Update(0, snap)
	if res.NoChange || res.Modified != 1 || res.Added != 0 || res.Removed != 0 || res.Full {
		t.Fatalf("stored previous snapshot was aliased to caller slice: %+v", res)
	}
	if res.Changed != 1 || res.Total != 4 {
		t.Fatalf("unexpected clone-test counts: %+v", res)
	}
	if !strings.Contains(res.Text, `~ [1] Text "新标题" (was: "原标题")`) {
		t.Fatalf("unexpected diff after caller mutation:\n%s", res.Text)
	}
}

func TestScreenDifferHeuristicsMovedToggledAndTypeChange(t *testing.T) {
	// 4 special nodes + 8 fixed nodes = 12 total; 1 added + 3 modified + 1 removed = 5 changed
	// (5/12 < 0.5) so the result stays incremental.
	mkFixed := func() []UINode {
		nodes := make([]UINode, 8)
		for i := range nodes {
			nodes[i] = UINode{
				ID: i + 5, Type: "Text", Label: fmt.Sprintf("固定%d", i+1),
				ResourceID: fmt.Sprintf("fixed_%d", i+1), Bounds: [4]int{0, 700 + i*100, 200, 760 + i*100},
			}
		}
		return nodes
	}
	prevNodes := []UINode{
		// No ResourceID: must be matched by Type+Label although it moved 200px down.
		diffTestBtnNode(1, "关注", "", [4]int{0, 500, 200, 560}),
		// Same ResourceID, Clickable flag flips false -> true.
		{ID: 2, Type: "Btn", Label: "赞", ResourceID: "like_btn", Bounds: [4]int{0, 600, 300, 660}, Clickable: false},
		// Same ResourceID, Checked flag flips false -> true.
		{ID: 3, Type: "Switch", Label: "开关", ResourceID: "toggle", Bounds: [4]int{700, 600, 900, 660}, Checkable: true, Checked: false},
		// Different Type at the same place must be removed + added, not modified.
		diffTestTextNode(4, "旧标题", [4]int{0, 300, 1080, 360}),
	}
	prevNodes = append(prevNodes, mkFixed()...)

	curNodes := []UINode{
		{ID: 1, Type: "Btn", Label: "关注", Bounds: [4]int{0, 700, 200, 760}, Clickable: true},
		{ID: 2, Type: "Btn", Label: "赞", ResourceID: "like_btn", Bounds: [4]int{0, 600, 300, 660}, Clickable: true},
		{ID: 3, Type: "Switch", Label: "开关", ResourceID: "toggle", Bounds: [4]int{700, 600, 900, 660}, Checkable: true, Checked: true},
		diffTestBtnNode(4, "新标题", "", [4]int{0, 300, 1080, 360}),
	}
	curNodes = append(curNodes, mkFixed()...)

	prev := diffTestSnapshot("com.demo", ".Main", prevNodes)
	cur := diffTestSnapshot("com.demo", ".Main", curNodes)
	d := NewScreenDiffer()
	if res := d.Update(0, prev); !res.Full {
		t.Fatalf("first frame must be full: %+v", res)
	}
	res := d.Update(0, cur)

	wantText := strings.Join([]string{
		"ScreenDiff: diff (+1 added, ~3 changed, -1 removed; 12 nodes)",
		`~ [1] Btn "关注" (click)`,
		`~ [2] Btn "赞" (click)`,
		`~ [3] Switch "开关" (checked)`,
		`+ [4] Btn "新标题" (click)`,
		`- [4] Text "旧标题"`,
	}, "\n")
	if res.Text != wantText {
		t.Fatalf("unexpected heuristic diff text\n got:\n%s\nwant:\n%s", res.Text, wantText)
	}
	if res.Full || res.Mode != ScreenDiffModeDiff || res.NoChange {
		t.Fatalf("expected incremental diff: %+v", res)
	}
	if res.Added != 1 || res.Removed != 1 || res.Modified != 3 || res.Changed != 5 || res.Total != 12 {
		t.Fatalf("unexpected heuristic counts: %+v", res)
	}
}

func TestScreenDifferDuplicateLabelsPickNearest(t *testing.T) {
	fixed := func() []UINode {
		nodes := make([]UINode, 4)
		for i := range nodes {
			nodes[i] = UINode{
				ID: i + 1, Type: "Text", Label: fmt.Sprintf("固定%d", i+1),
				ResourceID: fmt.Sprintf("fixed_%d", i+1), Bounds: [4]int{0, 700 + i*100, 200, 760 + i*100},
			}
		}
		return nodes
	}
	prevNodes := append(fixed(),
		diffTestTextNode(5, "删除", [4]int{0, 100, 300, 160}),
		diffTestTextNode(6, "删除", [4]int{0, 300, 300, 360}),
	)
	// Only one duplicate-label node remains, moved slightly from the *second* previous node.
	// Nearest matching must pair it with previous node 6 and report node 5 as removed.
	curNodes := append(fixed(), diffTestTextNode(5, "删除", [4]int{0, 320, 300, 380}))

	prev := diffTestSnapshot("com.demo", ".Main", prevNodes)
	cur := diffTestSnapshot("com.demo", ".Main", curNodes)
	d := NewScreenDiffer()
	d.Update(0, prev)
	res := d.Update(0, cur)

	wantText := strings.Join([]string{
		"ScreenDiff: diff (+0 added, ~1 changed, -1 removed; 5 nodes)",
		`~ [5] Text "删除"`,
		`- [5] Text "删除"`,
	}, "\n")
	if res.Text != wantText {
		t.Fatalf("duplicate labels were not matched to the nearest previous node\n got:\n%s\nwant:\n%s", res.Text, wantText)
	}
	if res.Added != 0 || res.Removed != 1 || res.Modified != 1 || res.Changed != 2 || res.Total != 6 || res.Full {
		t.Fatalf("unexpected duplicate-label matching counts: %+v", res)
	}
}

func TestScreenSnapshotFromUITree(t *testing.T) {
	ui := &UITreeResult{
		Package: "com.demo",
		Text:    "App: com.demo (1080x2400, 1 nodes, ~12 tok)\n[1] Text \"首页\"",
		Nodes: []UINode{
			diffTestTextNode(1, "首页", [4]int{0, 0, 200, 80}),
		},
	}
	snap := ScreenSnapshotFromUITree(ui, ".MainActivity")
	if snap.Package != "com.demo" || snap.Activity != ".MainActivity" || snap.Text != ui.Text || len(snap.Nodes) != 1 {
		t.Fatalf("unexpected snapshot from UITreeResult: %+v", snap)
	}
	// The adapter must copy the node slice.
	ui.Nodes[0].Label = "被修改"
	if snap.Nodes[0].Label != "首页" {
		t.Fatalf("ScreenSnapshotFromUITree aliased the UITreeResult node slice")
	}

	// A snapshot built from a real PurifyUITree result diffs cleanly.
	raw := []RawUINode{
		{Cls: "android.widget.TextView", Pkg: "com.demo", Text: "首页", Bounds: [4]int{0, 0, 200, 80}, Depth: 1},
		{Cls: "android.widget.Button", Pkg: "com.demo", ID: "com.demo:id/search_btn", Text: "搜索", Bounds: [4]int{900, 100, 1080, 180}, Flags: "c", Depth: 1},
	}
	tree := PurifyUITree(raw, "com.demo", 1080, 2400, UITreeOptions{})
	snap = ScreenSnapshotFromUITree(tree, ".Main")
	if snap.Package != "com.demo" || snap.Activity != ".Main" || snap.Text != tree.Text || len(snap.Nodes) != len(tree.Nodes) || len(snap.Nodes) == 0 {
		t.Fatalf("unexpected snapshot from purified tree: %+v (tree nodes %d)", snap, len(tree.Nodes))
	}

	if nilSnap := ScreenSnapshotFromUITree(nil, ".Main"); nilSnap.Activity != ".Main" || nilSnap.Package != "" || nilSnap.Text != "" || len(nilSnap.Nodes) != 0 {
		t.Fatalf("nil UITreeResult should produce an empty snapshot with activity: %+v", nilSnap)
	}
}

func TestScreenDifferZeroValue(t *testing.T) {
	var d ScreenDiffer
	snap := diffTestSnapshot("com.demo", ".Main", []UINode{diffTestTextNode(1, "A", [4]int{0, 0, 100, 50})})
	if res := d.Update(0, snap); !res.Full || res.Reason != "first_frame" {
		t.Fatalf("zero-value ScreenDiffer first update must be full: %+v", res)
	}
	if res := d.Update(0, snap); !res.NoChange {
		t.Fatalf("zero-value ScreenDiffer second update must be no-change: %+v", res)
	}
	d.ResetAll()
	if res := d.Update(0, snap); !res.Full {
		t.Fatalf("zero-value ScreenDiffer after ResetAll must be full: %+v", res)
	}
}
