package backend

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
)

const (
	// ScreenDiffModeFull is returned when the caller should use the whole snapshot text.
	ScreenDiffModeFull = "full"
	// ScreenDiffModeDiff is returned when Text is an incremental +/~/- change list (or the
	// concise "no changes" header).
	ScreenDiffModeDiff = "diff"

	// ScreenDiffFullThreshold is the changed/total ratio strictly above which a full
	// snapshot is emitted instead of an incremental diff.
	ScreenDiffFullThreshold = 0.5
)

// ScreenSnapshot is one purified UI frame (typically from PurifyUITree) for a display.
// Activity is optional; when it is empty on both frames only Package is compared.
type ScreenSnapshot struct {
	Package  string   `json:"package,omitempty"`
	Activity string   `json:"activity,omitempty"`
	Nodes    []UINode `json:"nodes,omitempty"`
	Text     string   `json:"text,omitempty"`
}

// ScreenDiffResult is the outcome of ScreenDiffer.Update.
//
// Full results (Mode="full") have Text == snapshot.Text and Reason set to one of
// "first_frame", "package_changed", "activity_changed", or "change_ratio".
//
// Incremental results (Mode="diff") have Reason == "" and Text formatted as:
//
//	ScreenDiff: diff (+A added, ~M changed, -R removed; N nodes)
//	+ [id] Type "label" (props)          new nodes, in current UI order
//	~ [id] Type "label" (props) (was: "old label")   changed nodes, in current UI order
//	- [id] Type "label" (props)          removed nodes, in previous UI order
//
// Only added/changed/removed nodes are listed; unchanged nodes are omitted. Added and
// changed lines use the current node ID; removed lines use the previous node ID. The
// " (was: ...)" suffix is only present when a changed node's label differs.
//
// When nothing changed, Text is exactly "ScreenDiff: no changes (N nodes)" and
// NoChange is true. N is the current node count.
//
// Changed counts added+removed+modified; Total is max(previous,current) node count, at
// least 1. Full is chosen when changed/Total > 0.5, or on the first frame for a display,
// or when Package/Activity changed.
type ScreenDiffResult struct {
	Text     string `json:"text"`
	Mode     string `json:"mode"`
	Reason   string `json:"reason,omitempty"`
	Full     bool   `json:"full"`
	NoChange bool   `json:"no_change,omitempty"`
	Added    int    `json:"added"`
	Removed  int    `json:"removed"`
	Modified int    `json:"modified"`
	Changed  int    `json:"changed"`
	Total    int    `json:"total"`
}

// ScreenDiffer keeps the previous ScreenSnapshot per display ID and produces incremental
// screen diffs. It is safe for concurrent use; the zero value is ready to use.
type ScreenDiffer struct {
	mu   sync.Mutex
	prev map[int]ScreenSnapshot
}

// NewScreenDiffer returns an empty, ready-to-use ScreenDiffer.
func NewScreenDiffer() *ScreenDiffer {
	return &ScreenDiffer{prev: make(map[int]ScreenSnapshot)}
}

// ScreenSnapshotFromUITree is a convenience adapter that builds a ScreenSnapshot from a
// PurifyUITree result. The node slice is copied; the caller supplies the current activity.
func ScreenSnapshotFromUITree(tree *UITreeResult, activity string) ScreenSnapshot {
	if tree == nil {
		return ScreenSnapshot{Activity: activity}
	}
	nodes := make([]UINode, len(tree.Nodes))
	copy(nodes, tree.Nodes)
	return ScreenSnapshot{
		Package:  tree.Package,
		Activity: activity,
		Nodes:    nodes,
		Text:     tree.Text,
	}
}

// Update records snapshot as the newest frame for displayID and returns the diff against
// the previous frame for that display. The caller's slice is copied, so later mutations do
// not affect future diffs.
func (d *ScreenDiffer) Update(displayID int, snapshot ScreenSnapshot) ScreenDiffResult {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.prev == nil {
		d.prev = make(map[int]ScreenSnapshot)
	}
	cur := cloneScreenSnapshot(snapshot)
	prev, existed := d.prev[displayID]

	diff := diffNodeLists(prev.Nodes, cur.Nodes)
	added, removed, modified := len(diff.added), len(diff.removed), len(diff.modified)
	changed := added + removed + modified
	total := len(prev.Nodes)
	if len(cur.Nodes) > total {
		total = len(cur.Nodes)
	}
	if total < 1 {
		total = 1
	}
	res := ScreenDiffResult{
		Added:    added,
		Removed:  removed,
		Modified: modified,
		Changed:  changed,
		Total:    total,
	}

	switch {
	case !existed:
		res.Full, res.Mode, res.Reason, res.Text = true, ScreenDiffModeFull, "first_frame", cur.Text
	case prev.Package != cur.Package:
		res.Full, res.Mode, res.Reason, res.Text = true, ScreenDiffModeFull, "package_changed", cur.Text
	case prev.Activity != cur.Activity:
		res.Full, res.Mode, res.Reason, res.Text = true, ScreenDiffModeFull, "activity_changed", cur.Text
	case float64(changed)/float64(total) > ScreenDiffFullThreshold:
		res.Full, res.Mode, res.Reason, res.Text = true, ScreenDiffModeFull, "change_ratio", cur.Text
	default:
		res.Mode = ScreenDiffModeDiff
		if changed == 0 {
			res.NoChange = true
			res.Text = fmt.Sprintf("ScreenDiff: no changes (%d nodes)", len(cur.Nodes))
		} else {
			res.Text = formatIncrementalScreenDiff(prev, cur, diff)
		}
	}

	d.prev[displayID] = cur
	return res
}

// Reset drops the previous frame for displayID, so the next Update is treated as a first
// frame (full snapshot). Resetting an unknown display is a no-op.
func (d *ScreenDiffer) Reset(displayID int) {
	d.mu.Lock()
	delete(d.prev, displayID)
	d.mu.Unlock()
}

// ResetAll drops all remembered frames for all displays.
func (d *ScreenDiffer) ResetAll() {
	d.mu.Lock()
	d.prev = make(map[int]ScreenSnapshot)
	d.mu.Unlock()
}

func cloneScreenSnapshot(s ScreenSnapshot) ScreenSnapshot {
	out := s
	if s.Nodes != nil {
		out.Nodes = make([]UINode, len(s.Nodes))
		copy(out.Nodes, s.Nodes)
	}
	return out
}

type nodeModification struct {
	prevIdx int
	currIdx int
}

type nodeDiffResult struct {
	added    []int
	removed  []int
	modified []nodeModification
}

// diffNodeLists matches previous nodes to current nodes and classifies the rest.
// Matching passes (each only considers still-unmatched nodes):
//  1. exact content equality (ID ignored) -> unchanged;
//  2. same non-empty ResourceID -> modified, preferring same Type/Label/flags then nearest;
//  3. same Type and same non-empty Label -> modified, nearest first;
//  4. same Type in the same place (>=50% overlap of the smaller box or center distance
//     <=48px) -> modified (e.g. text edited in place, button label swapped, checkbox toggled);
//  5. everything left over is added or removed.
func diffNodeLists(prev, cur []UINode) nodeDiffResult {
	prevMatched := make([]bool, len(prev))
	currMatched := make([]bool, len(cur))
	modified := make([]nodeModification, 0)
	pair := func(i, j int) {
		prevMatched[i], currMatched[j] = true, true
		if !sameNodeContent(prev[i], cur[j]) {
			modified = append(modified, nodeModification{prevIdx: i, currIdx: j})
		}
	}

	// Pass 1: exact content equality (node IDs may shift when nodes are inserted/removed).
	for i := range prev {
		best, bestDist := -1, math.MaxInt
		for j := range cur {
			if currMatched[j] || !sameNodeContent(prev[i], cur[j]) {
				continue
			}
			if d := centerDistance(prev[i].Bounds, cur[j].Bounds); d < bestDist {
				best, bestDist = j, d
			}
		}
		if best >= 0 {
			pair(i, best)
		}
	}

	// Pass 2: stable ResourceID identity, even when label/bounds/flags changed.
	type ridCandidate struct {
		i, j                       int
		sameType, sameLabel, flags bool
		dist                       int
	}
	var ridCandidates []ridCandidate
	for i := range prev {
		if prevMatched[i] || prev[i].ResourceID == "" {
			continue
		}
		for j := range cur {
			if currMatched[j] || cur[j].ResourceID != prev[i].ResourceID {
				continue
			}
			ridCandidates = append(ridCandidates, ridCandidate{
				i: i, j: j,
				sameType:  prev[i].Type == cur[j].Type,
				sameLabel: prev[i].Label == cur[j].Label,
				flags:     sameNodeFlags(prev[i], cur[j]),
				dist:      centerDistance(prev[i].Bounds, cur[j].Bounds),
			})
		}
	}
	sort.SliceStable(ridCandidates, func(a, b int) bool {
		x, y := ridCandidates[a], ridCandidates[b]
		if x.sameType != y.sameType {
			return x.sameType
		}
		if x.sameLabel != y.sameLabel {
			return x.sameLabel
		}
		if x.flags != y.flags {
			return x.flags
		}
		if x.dist != y.dist {
			return x.dist < y.dist
		}
		if x.i != y.i {
			return x.i < y.i
		}
		return x.j < y.j
	})
	for _, c := range ridCandidates {
		if prevMatched[c.i] || currMatched[c.j] {
			continue
		}
		pair(c.i, c.j)
	}

	// Pass 3: same Type + same non-empty label, nearest first (covers moved/toggled nodes
	// without a ResourceID). Label identity is strong enough to survive scrolling.
	type labelCandidate struct {
		i, j      int
		sameFlags bool
		dist      int
	}
	var labelCandidates []labelCandidate
	for i := range prev {
		if prevMatched[i] || prev[i].Label == "" {
			continue
		}
		for j := range cur {
			if currMatched[j] || cur[j].Label != prev[i].Label || cur[j].Type != prev[i].Type {
				continue
			}
			labelCandidates = append(labelCandidates, labelCandidate{
				i: i, j: j,
				sameFlags: sameNodeFlags(prev[i], cur[j]),
				dist:      centerDistance(prev[i].Bounds, cur[j].Bounds),
			})
		}
	}
	sort.SliceStable(labelCandidates, func(a, b int) bool {
		x, y := labelCandidates[a], labelCandidates[b]
		if x.dist != y.dist {
			return x.dist < y.dist
		}
		if x.sameFlags != y.sameFlags {
			return x.sameFlags
		}
		if x.i != y.i {
			return x.i < y.i
		}
		return x.j < y.j
	})
	for _, c := range labelCandidates {
		if prevMatched[c.i] || currMatched[c.j] {
			continue
		}
		pair(c.i, c.j)
	}

	// Pass 4: same Type occupying the same region, regardless of label/state changes.
	type spatialCandidate struct {
		i, j    int
		overlap float64
		dist    int
	}
	var spatialCandidates []spatialCandidate
	for i := range prev {
		if prevMatched[i] {
			continue
		}
		for j := range cur {
			if currMatched[j] || cur[j].Type != prev[i].Type {
				continue
			}
			overlap := rectOverlapOverMin(prev[i].Bounds, cur[j].Bounds)
			dist := centerDistance(prev[i].Bounds, cur[j].Bounds)
			if overlap < 0.5 && dist > 48 {
				continue
			}
			spatialCandidates = append(spatialCandidates, spatialCandidate{i: i, j: j, overlap: overlap, dist: dist})
		}
	}
	sort.SliceStable(spatialCandidates, func(a, b int) bool {
		x, y := spatialCandidates[a], spatialCandidates[b]
		if x.overlap != y.overlap {
			return x.overlap > y.overlap
		}
		if x.dist != y.dist {
			return x.dist < y.dist
		}
		if x.i != y.i {
			return x.i < y.i
		}
		return x.j < y.j
	})
	for _, c := range spatialCandidates {
		if prevMatched[c.i] || currMatched[c.j] {
			continue
		}
		pair(c.i, c.j)
	}

	out := nodeDiffResult{modified: modified}
	for j := range cur {
		if !currMatched[j] {
			out.added = append(out.added, j)
		}
	}
	for i := range prev {
		if !prevMatched[i] {
			out.removed = append(out.removed, i)
		}
	}
	sort.SliceStable(out.modified, func(a, b int) bool {
		return out.modified[a].currIdx < out.modified[b].currIdx
	})
	return out
}

func sameNodeContent(a, b UINode) bool {
	return a.Type == b.Type &&
		a.Label == b.Label &&
		a.ResourceID == b.ResourceID &&
		a.Bounds == b.Bounds &&
		a.Clickable == b.Clickable &&
		a.Scrollable == b.Scrollable &&
		a.Editable == b.Editable &&
		a.Checkable == b.Checkable &&
		a.Checked == b.Checked &&
		a.Selected == b.Selected
}

func sameNodeFlags(a, b UINode) bool {
	return a.Clickable == b.Clickable &&
		a.Scrollable == b.Scrollable &&
		a.Editable == b.Editable &&
		a.Checkable == b.Checkable &&
		a.Checked == b.Checked &&
		a.Selected == b.Selected
}

func centerDistance(a, b [4]int) int {
	ax, ay := rectCenter(a)
	bx, by := rectCenter(b)
	return absInt(ax-bx) + absInt(ay-by)
}

// rectOverlapOverMin returns the intersection area divided by the smaller rectangle's area.
func rectOverlapOverMin(a, b [4]int) float64 {
	aw, ah := a[2]-a[0], a[3]-a[1]
	bw, bh := b[2]-b[0], b[3]-b[1]
	if aw <= 0 || ah <= 0 || bw <= 0 || bh <= 0 {
		return 0
	}
	ix1, iy1 := max(a[0], b[0]), max(a[1], b[1])
	ix2, iy2 := minInt(a[2], b[2]), minInt(a[3], b[3])
	if ix2 <= ix1 || iy2 <= iy1 {
		return 0
	}
	inter := float64((ix2 - ix1) * (iy2 - iy1))
	minArea := float64(minInt(aw*ah, bw*bh))
	if minArea <= 0 {
		return 0
	}
	return inter / minArea
}

func formatIncrementalScreenDiff(prev, cur ScreenSnapshot, diff nodeDiffResult) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "ScreenDiff: diff (+%d added, ~%d changed, -%d removed; %d nodes)",
		len(diff.added), len(diff.modified), len(diff.removed), len(cur.Nodes))

	addedSet := make(map[int]struct{}, len(diff.added))
	for _, j := range diff.added {
		addedSet[j] = struct{}{}
	}
	modByCurr := make(map[int]int, len(diff.modified))
	for _, m := range diff.modified {
		modByCurr[m.currIdx] = m.prevIdx
	}

	// Added and changed lines are emitted in current UI order, using the current node ID.
	for j := range cur.Nodes {
		if _, ok := addedSet[j]; ok {
			sb.WriteString("\n+ ")
			sb.WriteString(formatNodeLine(cur.Nodes[j]))
			continue
		}
		if i, ok := modByCurr[j]; ok {
			sb.WriteString("\n~ ")
			sb.WriteString(formatNodeLine(cur.Nodes[j]))
			if prev.Nodes[i].Label != cur.Nodes[j].Label {
				oldLabel := strings.ReplaceAll(prev.Nodes[i].Label, `"`, `'`)
				fmt.Fprintf(&sb, " (was: %q)", oldLabel)
			}
		}
	}
	// Removed lines follow, in previous UI order, using the previous node ID.
	for _, i := range diff.removed {
		sb.WriteString("\n- ")
		sb.WriteString(formatNodeLine(prev.Nodes[i]))
	}
	return sb.String()
}
