package patch

import (
	"fmt"
	"strings"
)

// segment is one step of a finding's field path: a map key, optionally
// followed by a list item selected by name, as in containers[name=app].
type segment struct {
	key  string
	item string // name of the list item, or "" for a plain key
}

// parsePath splits a manifest field path such as
// spec.template.spec.containers[name=app].securityContext.privileged.
func parsePath(path string) ([]segment, error) {
	var out []segment
	for _, part := range strings.Split(path, ".") {
		seg := segment{key: part}
		if i := strings.IndexByte(part, '['); i >= 0 {
			sel := part[i:]
			if !strings.HasPrefix(sel, "[name=") || !strings.HasSuffix(sel, "]") {
				return nil, fmt.Errorf("field path %q: unsupported selector %q", path, sel)
			}
			seg = segment{key: part[:i], item: strings.TrimSuffix(strings.TrimPrefix(sel, "[name="), "]")}
		}
		if seg.key == "" {
			return nil, fmt.Errorf("field path %q has an empty segment", path)
		}
		out = append(out, seg)
	}
	return out, nil
}

// step returns the child of node for seg. With create set, missing maps are
// added; a missing list item is never created.
func step(node map[string]any, seg segment, create bool) (map[string]any, bool) {
	child, ok := node[seg.key]
	if seg.item == "" {
		m, isMap := child.(map[string]any)
		if !ok && create {
			m = map[string]any{}
			node[seg.key] = m
			return m, true
		}
		return m, isMap
	}
	list, _ := child.([]any)
	for _, el := range list {
		if m, isMap := el.(map[string]any); isMap && m["name"] == seg.item {
			return m, true
		}
	}
	return nil, false
}

// get returns the value at path, if every step exists.
func get(obj map[string]any, path string) (any, bool) {
	segs, err := parsePath(path)
	if err != nil {
		return nil, false
	}
	node := obj
	for _, seg := range segs[:len(segs)-1] {
		var ok bool
		if node, ok = step(node, seg, false); !ok {
			return nil, false
		}
	}
	last := segs[len(segs)-1]
	if last.item != "" {
		m, ok := step(node, last, false)
		return m, ok
	}
	v, ok := node[last.key]
	return v, ok
}

// set writes value at path, adding missing maps on the way. It fails when a
// list item on the path does not exist.
func set(obj map[string]any, path string, value any) error {
	segs, err := parsePath(path)
	if err != nil {
		return err
	}
	node := obj
	for _, seg := range segs[:len(segs)-1] {
		var ok bool
		if node, ok = step(node, seg, true); !ok {
			return fmt.Errorf("field path %q: %s is missing or not an object", path, seg.key)
		}
	}
	last := segs[len(segs)-1]
	if last.item != "" {
		return fmt.Errorf("field path %q: cannot replace a list item", path)
	}
	node[last.key] = value
	return nil
}

// del removes the value at path, if present.
func del(obj map[string]any, path string) {
	segs, err := parsePath(path)
	if err != nil {
		return
	}
	node := obj
	for _, seg := range segs[:len(segs)-1] {
		var ok bool
		if node, ok = step(node, seg, false); !ok {
			return
		}
	}
	delete(node, segs[len(segs)-1].key)
}

// parent drops the last segment of a field path.
func parent(path string) string {
	if i := strings.LastIndexByte(path, '.'); i >= 0 {
		return path[:i]
	}
	return ""
}
