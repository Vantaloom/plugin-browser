package service

import "strings"

// axQuery filters the tree (Devin query): role and name are exact (case-insensitive); text is a substring of the
// node's own name / value — or, combined with role or name, of anything in its subtree; state is one serialized state.
type axQuery struct {
	role, name, text, state string
}

func (q axQuery) empty() bool {
	return q.role == "" && q.name == "" && q.text == "" && q.state == ""
}

func normalizeStateFilter(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if strings.HasSuffix(s, "=true") {
		base := strings.TrimSuffix(s, "=true")
		switch base {
		case "checked", "pressed", "expanded":
			return s
		}
		return base
	}
	return s
}

type axMatch struct {
	tree *axTree
	id   string
}

func runAXQuery(trees []*axTree, q axQuery) []axMatch {
	role := strings.ToLower(strings.TrimSpace(q.role))
	name := strings.ToLower(squashSpace(q.name))
	text := strings.ToLower(squashSpace(q.text))
	state := normalizeStateFilter(q.state)
	var matches []axMatch
	for _, t := range trees {
		sub := map[string]string{}
		var subtree func(id string) string
		subtree = func(id string) string {
			if s, ok := sub[id]; ok {
				return s
			}
			n := t.byID[id]
			if n == nil {
				return ""
			}
			var b strings.Builder
			b.WriteString(strings.ToLower(n.name()))
			b.WriteByte(' ')
			b.WriteString(strings.ToLower(n.Value.str()))
			for _, c := range n.ChildIDs {
				if b.Len() > 4000 {
					break
				}
				b.WriteByte(' ')
				b.WriteString(subtree(c))
			}
			s := b.String()
			sub[id] = s
			return s
		}
		listed := map[string]bool{}
		for _, id := range t.order {
			n := t.byID[id]
			r := n.role()
			// Text alone also finds plain text: the match is the element that shows it.
			if r == "StaticText" && text != "" && role == "" && name == "" && state == "" && !n.Ignored {
				if !strings.Contains(strings.ToLower(n.name()), text) {
					continue
				}
				owner := id
				for p := n.ParentID; p != ""; {
					pn := t.byID[p]
					if pn == nil {
						break
					}
					pr := pn.role()
					if pr == "RootWebArea" {
						break
					}
					if !pn.Ignored && !axSkipRoles[pr] && !(axTransparentRoles[pr] && pn.name() == "" && pn.prop("focusable") != "true") {
						owner = p
						break
					}
					p = pn.ParentID
				}
				if !listed[owner] {
					listed[owner] = true
					matches = append(matches, axMatch{tree: t, id: owner})
				}
				continue
			}
			if n.Ignored || r == "StaticText" || axSkipRoles[r] || r == "RootWebArea" {
				continue
			}
			if axTransparentRoles[r] && n.name() == "" && n.prop("focusable") != "true" {
				continue
			}
			if role != "" && strings.ToLower(r) != role {
				continue
			}
			if name != "" && strings.ToLower(n.name()) != name {
				continue
			}
			if state != "" {
				found := false
				for _, st := range n.states() {
					if strings.ToLower(st) == state {
						found = true
						break
					}
				}
				if !found {
					continue
				}
			}
			if text != "" {
				if role != "" || name != "" {
					if !strings.Contains(subtree(id), text) {
						continue
					}
				} else if !strings.Contains(strings.ToLower(n.name()), text) && !strings.Contains(strings.ToLower(n.Value.str()), text) {
					continue
				}
			}
			if !listed[id] {
				listed[id] = true
				matches = append(matches, axMatch{tree: t, id: id})
			}
		}
	}
	// A match inside another match is already listed with its ancestor.
	return dropNestedMatches(matches)
}

func dropNestedMatches(ms []axMatch) []axMatch {
	in := map[*axTree]map[string]bool{}
	for _, m := range ms {
		if in[m.tree] == nil {
			in[m.tree] = map[string]bool{}
		}
		in[m.tree][m.id] = true
	}
	var out []axMatch
	for _, m := range ms {
		nested := false
		for p := m.tree.byID[m.id].ParentID; p != ""; {
			if in[m.tree][p] {
				nested = true
				break
			}
			pn := m.tree.byID[p]
			if pn == nil {
				break
			}
			p = pn.ParentID
		}
		if !nested {
			out = append(out, m)
		}
	}
	return out
}

// diffLines compares two full renderings of one document by node key.
func diffLines(base map[string]string, cur []axLine) (added, removed, changed []string) {
	seen := map[string]bool{}
	for _, l := range cur {
		if l.key == "" {
			continue
		}
		seen[l.key] = true
		old, ok := base[l.key]
		switch {
		case !ok:
			added = append(added, "+ "+l.body)
		case old != l.body:
			changed = append(changed, "~ "+l.body)
		}
	}
	for k, body := range base {
		if !seen[k] {
			removed = append(removed, "- "+body)
		}
	}
	return
}

func linesToBase(lines []axLine) map[string]string {
	m := make(map[string]string, len(lines))
	for _, l := range lines {
		if l.key != "" {
			m[l.key] = l.body
		}
	}
	return m
}
