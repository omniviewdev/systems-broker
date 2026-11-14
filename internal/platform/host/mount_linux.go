//go:build linux

package host

import (
	"context"
	"errors"
	"path"
	"strings"
)

type mountTreeNode struct {
	child, sibling int
	enter, exit    int
}

type mountTree struct {
	paths map[string]int
	nodes []mountTreeNode
}

// Index the complete mount table before resolving any pathname. A covered local
// mount can otherwise resolve through a different, possibly remote, filesystem.
func indexMountTree(ctx context.Context, mounts []mountInfo) (*mountTree, error) {
	tree := &mountTree{
		paths: make(map[string]int, len(mounts)),
		nodes: make([]mountTreeNode, len(mounts)),
	}
	ids := make(map[string]int, len(mounts))
	for at := range mounts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		mount := &mounts[at]
		if _, exists := ids[mount.id]; exists {
			return nil, errors.New("duplicate native mount ID")
		}
		ids[mount.id] = at
		if _, exists := tree.paths[mount.mount]; exists {
			tree.paths[mount.mount] = -1
		} else {
			tree.paths[mount.mount] = at
		}
		tree.nodes[at].child, tree.nodes[at].sibling = -1, -1
	}
	roots := make([]int, 0, 1)
	for at := range mounts {
		parent, exists := ids[mounts[at].parent]
		if !exists || parent == at {
			roots = append(roots, at)
			continue
		}
		tree.nodes[at].sibling = tree.nodes[parent].child
		tree.nodes[parent].child = at
	}
	if err := tree.number(ctx, roots); err != nil {
		return nil, err
	}
	return tree, nil
}

func (t *mountTree) number(ctx context.Context, roots []int) error {
	stack := make([]int, 0, len(t.nodes))
	clock := 1
	for _, root := range roots {
		stack = append(stack, root)
		for len(stack) != 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			at := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if at < 0 {
				t.nodes[^at].exit = clock
				clock++
				continue
			}
			if t.nodes[at].enter != 0 {
				continue
			}
			t.nodes[at].enter = clock
			clock++
			stack = append(stack, ^at)
			for child := t.nodes[at].child; child >= 0; child = t.nodes[child].sibling {
				stack = append(stack, child)
			}
		}
	}
	return nil
}

func (t *mountTree) queryable(at int, mounts []mountInfo) bool {
	candidate := &t.nodes[at]
	if candidate.enter == 0 || !strings.HasPrefix(mounts[at].mount, "/") {
		return false
	}
	for prefix := mounts[at].mount; ; prefix = path.Dir(prefix) {
		if ancestor, exists := t.paths[prefix]; exists {
			// Duplicate paths are mount stacks. Do not guess their visible top,
			// even when the currently visible mount also looks local.
			if ancestor < 0 || !safeLocalFilesystem(mounts[ancestor].fs) {
				return false
			}
			parent := &t.nodes[ancestor]
			if parent.enter > candidate.enter || parent.exit < candidate.exit {
				return false
			}
		}
		if prefix == "/" {
			return true
		}
	}
}
