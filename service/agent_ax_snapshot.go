package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"vantaloom.dev/plugins/browser/cdp"
)

// The agent reads a page as Chrome's accessibility tree (Devin `computer` inspect / query / diff): one line per node,
// `@e12 button "Sign in" = "value" -> url [states]`, indentation = hierarchy. Every element line carries a ref; refs are
// global (they name their page) and stay the same for the same element while the page's document is unchanged, so
// back-to-back or parallel queries never expire each other's refs. A new document expires them (agent_refs.go).

type axValue struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
}

func (v *axValue) str() string {
	if v == nil || len(v.Value) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(v.Value, &s) == nil {
		return s
	}
	return strings.Trim(string(v.Value), `"`)
}

type axProperty struct {
	Name  string  `json:"name"`
	Value axValue `json:"value"`
}

type axNode struct {
	NodeID           string       `json:"nodeId"`
	Ignored          bool         `json:"ignored"`
	Role             *axValue     `json:"role"`
	Name             *axValue     `json:"name"`
	Value            *axValue     `json:"value"`
	Properties       []axProperty `json:"properties"`
	ChildIDs         []string     `json:"childIds"`
	ParentID         string       `json:"parentId"`
	BackendDOMNodeID int64        `json:"backendDOMNodeId"`
}

func (n *axNode) role() string { return n.Role.str() }
func (n *axNode) name() string { return squashSpace(n.Name.str()) }

func (n *axNode) prop(name string) string {
	for i := range n.Properties {
		if n.Properties[i].Name == name {
			return n.Properties[i].Value.str()
		}
	}
	return ""
}

// states serializes the node's interesting states: `focused`, `disabled`, `checked=false`, `expanded=true`, `level=2`…
func (n *axNode) states() []string {
	var out []string
	flag := func(prop, label string) {
		if n.prop(prop) == "true" {
			out = append(out, label)
		}
	}
	tri := func(prop string) {
		if v := n.prop(prop); v != "" {
			out = append(out, prop+"="+v)
		}
	}
	flag("focused", "focused")
	flag("disabled", "disabled")
	flag("readonly", "readonly")
	flag("required", "required")
	if v := n.prop("invalid"); v != "" && v != "false" {
		out = append(out, "invalid")
	}
	tri("checked")
	tri("pressed")
	tri("expanded")
	flag("selected", "selected")
	flag("modal", "modal")
	flag("multiselectable", "multiselectable")
	if v := n.prop("level"); v != "" && n.role() == "heading" {
		out = append(out, "level="+v)
	}
	return out
}

type axTree struct {
	frameID  string // empty for main frame; CDP frameId for child frames
	prefix   string // node keys of child frames are prefixed so ids from different frames never collide
	frameURL string
	rootID   string
	byID     map[string]*axNode
	order    []string
}

// Roles that never get their own line.
var axSkipRoles = map[string]bool{"InlineTextBox": true, "LineBreak": true, "ListMarker": true}

// Layout wrappers: without a name (and not focusable) their children are lifted to their level.
var axTransparentRoles = map[string]bool{
	"generic": true, "none": true, "presentation": true, "Section": true, "LabelText": true, "Div": true,
	"LayoutTable": true, "LayoutTableRow": true, "LayoutTableCell": true, "Pre": true, "Abbr": true, "Ruby": true,
	"strong": true, "emphasis": true, "Strong": true, "Emphasis": true, "Span": true, "Mark": true, "subscript": true,
	"superscript": true, "time": true, "code": true, "deletion": true, "insertion": true, "MenuListPopup": true,
}

func squashSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func clipRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "…"
}

// fetchAXTrees reads the main frame's tree plus the trees of same-process child frames (cross-origin frames live in
// another renderer and are reported as not readable).
func (h *Handler) fetchAXTrees(ctx context.Context, br *cdp.Browser, sid string) ([]*axTree, []string, error) {
	main, err := fetchOneAXTree(ctx, br, sid, "", "")
	if err != nil {
		return nil, nil, err
	}
	trees := []*axTree{main}
	var notes []string
	var frameTree struct {
		FrameTree cdpFrameTree `json:"frameTree"`
	}
	if br.Call(ctx, sid, "Page.getFrameTree", nil, &frameTree) == nil {
		var walk func(ft cdpFrameTree)
		walk = func(ft cdpFrameTree) {
			for _, child := range ft.ChildFrames {
				if len(trees) >= 8 {
					return
				}
				t, cErr := fetchOneAXTree(ctx, br, sid, child.Frame.ID, fmt.Sprintf("f%d:", len(trees)))
				if cErr != nil || t.rootID == "" {
					notes = append(notes, "iframe "+clipRunes(child.Frame.URL, 120)+": not readable here (cross-origin frame); use a screenshot")
				} else {
					t.frameURL = child.Frame.URL
					trees = append(trees, t)
				}
				walk(child)
			}
		}
		walk(frameTree.FrameTree)
	}
	return trees, notes, nil
}

type cdpFrameTree struct {
	Frame struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	} `json:"frame"`
	ChildFrames []cdpFrameTree `json:"childFrames"`
}

func fetchOneAXTree(ctx context.Context, br *cdp.Browser, sid, frameID, prefix string) (*axTree, error) {
	params := map[string]any{}
	if frameID != "" {
		params["frameId"] = frameID
	}
	var res struct {
		Nodes []*axNode `json:"nodes"`
	}
	if err := br.Call(ctx, sid, "Accessibility.getFullAXTree", params, &res); err != nil {
		return nil, err
	}
	t := &axTree{frameID: frameID, prefix: prefix, byID: make(map[string]*axNode, len(res.Nodes))}
	for _, n := range res.Nodes {
		t.byID[n.NodeID] = n
		t.order = append(t.order, n.NodeID)
	}
	for _, n := range res.Nodes {
		if n.ParentID == "" || t.byID[n.ParentID] == nil {
			t.rootID = n.NodeID
			break
		}
	}
	return t, nil
}

// axLine is one rendered line; key identifies the node across snapshots of one document (diff).
type axLine struct {
	key   string
	depth int
	body  string
	text  bool
	role  string
	name  string // element lines: the accessible name (a label text right before it repeats it)
}

func (l axLine) render() string {
	return strings.Repeat("  ", l.depth) + l.body
}

type axStats struct {
	nodes, images, unlabeledImages, canvases, videos int
}

type axRenderer struct {
	h        *Handler
	pageID   string
	gen      uint64
	elide    bool
	maxNodes int
	nodesOut int
	trunc    bool
	stats    axStats
}

const (
	axElideRunAbove = 8 // a run of more same-role siblings than this is elided …
	axElideKeep     = 5 // … keeping the first few
)

func (r *axRenderer) effectiveRole(t *axTree, id string) string {
	n := t.byID[id]
	if n == nil || n.Ignored {
		return ""
	}
	role := n.role()
	if axSkipRoles[role] || role == "StaticText" || (axTransparentRoles[role] && n.name() == "" && n.prop("focusable") != "true") {
		return ""
	}
	return role
}

func (r *axRenderer) children(t *axTree, ids []string, depth int) []axLine {
	var out []axLine
	for i := 0; i < len(ids); i++ {
		if r.trunc {
			return out
		}
		if r.elide {
			role := r.effectiveRole(t, ids[i])
			if role != "" {
				j := i
				for j < len(ids) && r.effectiveRole(t, ids[j]) == role {
					j++
				}
				if j-i > axElideRunAbove {
					for k := i; k < i+axElideKeep; k++ {
						out = append(out, r.node(t, ids[k], depth)...)
					}
					out = append(out, axLine{depth: depth, body: fmt.Sprintf("… %d more %s (query with role=%s and text=… to reach them)", j-i-axElideKeep, role, role), text: true})
					i = j - 1
					continue
				}
			}
		}
		out = append(out, r.node(t, ids[i], depth)...)
	}
	return dropLabelEchoes(mergeTextLines(out))
}

// dropLabelEchoes removes a text line that only repeats the name of the element right after it (a <label>'s text
// before its field).
func dropLabelEchoes(lines []axLine) []axLine {
	out := lines[:0]
	for i, l := range lines {
		if l.text && i+1 < len(lines) && !lines[i+1].text && lines[i+1].depth == l.depth && lines[i+1].name != "" &&
			strings.TrimSuffix(strings.TrimPrefix(l.body, `text "`), `"`) == lines[i+1].name {
			continue
		}
		out = append(out, l)
	}
	return out
}

// mergeTextLines joins consecutive text lines of one level into one line.
func mergeTextLines(lines []axLine) []axLine {
	out := lines[:0]
	for _, l := range lines {
		if n := len(out); n > 0 && l.text && out[n-1].text && l.depth == out[n-1].depth && strings.HasPrefix(l.body, `text "`) && strings.HasPrefix(out[n-1].body, `text "`) {
			prev := strings.TrimSuffix(strings.TrimPrefix(out[n-1].body, `text "`), `"`)
			cur := strings.TrimSuffix(strings.TrimPrefix(l.body, `text "`), `"`)
			out[n-1].body = `text "` + clipRunes(prev+" "+cur, 300) + `"`
			continue
		}
		out = append(out, l)
	}
	return out
}

func textOf(lines []axLine) (string, bool) {
	var parts []string
	for _, l := range lines {
		if !l.text || !strings.HasPrefix(l.body, `text "`) {
			return "", false
		}
		parts = append(parts, strings.TrimSuffix(strings.TrimPrefix(l.body, `text "`), `"`))
	}
	return strings.Join(parts, " "), true
}

func (r *axRenderer) node(t *axTree, id string, depth int) []axLine {
	n := t.byID[id]
	if n == nil || r.trunc {
		return nil
	}
	role := n.role()
	switch {
	case axSkipRoles[role]:
		return nil
	case n.Ignored || role == "RootWebArea":
		return r.children(t, n.ChildIDs, depth)
	case role == "StaticText":
		txt := n.name()
		if txt == "" {
			return nil
		}
		key := fmt.Sprintf("t%s%d", t.prefix, n.BackendDOMNodeID)
		if n.BackendDOMNodeID == 0 {
			key = "t" + t.prefix + n.NodeID
		}
		return []axLine{{key: key, depth: depth, body: `text "` + clipRunes(txt, 300) + `"`, text: true}}
	}
	name := n.name()
	if axTransparentRoles[role] && name == "" && n.prop("focusable") != "true" {
		return r.children(t, n.ChildIDs, depth)
	}
	if r.maxNodes > 0 && r.nodesOut >= r.maxNodes {
		r.trunc = true
		return nil
	}
	r.nodesOut++
	r.stats.nodes++
	switch role {
	case "image", "img":
		r.stats.images++
		if name == "" {
			r.stats.unlabeledImages++
		}
	case "Canvas", "canvas":
		r.stats.canvases++
	case "Video", "video":
		r.stats.videos++
	}

	var b strings.Builder
	if ref := r.h.agentRefFor(r.pageID, r.gen, t.frameID, n.BackendDOMNodeID, role, name); ref != "" {
		b.WriteString("@" + ref + " ")
	}
	b.WriteString(role)
	if name != "" {
		b.WriteString(` "` + clipRunes(name, 120) + `"`)
	}
	value := squashSpace(n.Value.str())
	if value != "" && value != name {
		b.WriteString(` = "` + clipRunes(value, 120) + `"`)
	}
	if u := n.prop("url"); u != "" && (role == "link" || role == "image" || role == "img") {
		b.WriteString(" -> " + clipRunes(u, 120))
	}
	if st := n.states(); len(st) > 0 {
		b.WriteString(" [" + strings.Join(st, " ") + "]")
	}
	line := axLine{key: fmt.Sprintf("n%s%d", t.prefix, n.BackendDOMNodeID), depth: depth, role: role, name: clipRunes(name, 120)}
	if n.BackendDOMNodeID == 0 {
		line.key = "n" + t.prefix + n.NodeID
	}
	kids := r.children(t, n.ChildIDs, depth+1)
	if joined, ok := textOf(kids); ok && len(kids) > 0 {
		switch {
		case name != "" && (strings.Contains(name, joined) || strings.Contains(joined, name)):
			kids = nil
		case value != "" && (strings.Contains(value, joined) || strings.Contains(joined, value)):
			kids = nil // a field's own text is its value
		case name == "":
			b.WriteString(`: "` + clipRunes(joined, 300) + `"`)
			kids = nil
		}
	}
	line.body = b.String()
	return append([]axLine{line}, kids...)
}

// renderTrees renders every frame's tree (child frames as extra roots).
func (r *axRenderer) renderTrees(trees []*axTree) []axLine {
	var out []axLine
	for i, t := range trees {
		if t.rootID == "" {
			continue
		}
		if i == 0 {
			out = append(out, r.node(t, t.rootID, 0)...)
			continue
		}
		out = append(out, axLine{depth: 0, body: "iframe " + clipRunes(t.frameURL, 120) + ":", text: true})
		out = append(out, r.node(t, t.rootID, 1)...)
	}
	return out
}

func renderLines(lines []axLine) string {
	var b strings.Builder
	for i, l := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(l.render())
	}
	return b.String()
}
