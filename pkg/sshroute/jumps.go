package sshroute

import (
	"context"
	"fmt"
	"slices"

	"github.com/omniviewdev/systems-broker/pkg/sshconfig"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

type jumpResolver struct {
	path    string
	active  [MaxHops]string
	targets []*sshtarget.Target
	depth   int
}

// ResolveJumps expands OpenSSH ProxyJump references, such as a target's
// ProxyJump list, into hops in dialing order. It applies the bounded static
// policy of [sshconfig.ResolveJump] to every hop, follows the first hop's own
// ProxyJump, rejects cycles, and allows at most [MaxHops] hops in total.
func ResolveJumps(ctx context.Context, path string, references []string) ([]*sshtarget.Target, error) {
	if len(references) == 0 {
		return nil, nil
	}
	resolver := jumpResolver{path: path, targets: make([]*sshtarget.Target, 0, MaxHops)}
	if err := resolver.collect(ctx, references); err != nil {
		return nil, err
	}
	return resolver.targets, nil
}

func (r *jumpResolver) collect(ctx context.Context, references []string) error {
	if len(references) > MaxHops-len(r.targets) || r.depth >= MaxHops {
		return fmt.Errorf("sshroute: ProxyJump supports at most %d total hops", MaxHops)
	}
	for index, reference := range references {
		if err := ctx.Err(); err != nil {
			return err
		}
		// ResolveJump applies explicit user/port overrides before static SSH
		// configuration expansion and enforces the same safety policy as Resolve.
		target, err := sshconfig.ResolveJump(ctx, r.path, reference)
		if err != nil {
			return fmt.Errorf("sshroute: resolving ProxyJump %q: %w", reference, err)
		}
		if slices.Contains(r.active[:r.depth], target.ID) {
			return fmt.Errorf("sshroute: ProxyJump configuration cycle at %q", reference)
		}
		// Explicit preceding jumps override a later hop's configured route,
		// just as an explicit OpenSSH jump chain does. The first hop still
		// uses its own configured route before joining the explicit chain.
		if index == 0 && len(target.ProxyJump) != 0 {
			r.active[r.depth] = target.ID
			r.depth++
			err = r.collect(ctx, target.ProxyJump)
			r.depth--
			if err != nil {
				return err
			}
		}
		if len(r.targets) >= MaxHops {
			return fmt.Errorf("sshroute: ProxyJump supports at most %d total hops", MaxHops)
		}
		r.targets = append(r.targets, &target)
	}
	return nil
}
