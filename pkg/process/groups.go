package process

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sunlightlinux/slinit/internal/nss"
)

// ResolveGroups turns supplementary-groups entries, each a name or a number,
// into GIDs, in their order and each once. A number is taken as it is: an
// admin may set a GID that has no entry (namespaces, dynamic IDs). A name
// that does not exist is left out and returned in unknown. Where there is no
// telling (the database cannot be read, or ctx ends first) the error says so:
// without its groups a service is not what was asked for. No entry gives nil.
func ResolveGroups(ctx context.Context, specs []string) (gids []uint32, unknown []string, err error) {
	seen := make(map[uint32]struct{}, len(specs))
	for _, spec := range specs {
		spec = strings.TrimSpace(spec)
		if spec == "" {
			continue
		}
		n, perr := strconv.ParseUint(spec, 10, 32)
		if perr != nil {
			g, err := nss.Group(ctx, spec)
			if nss.NotFound(err) {
				unknown = append(unknown, spec)
				continue
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return nil, nil, fmt.Errorf("supplementary-groups: the look-up of group %q got no answer in time: %w", spec, err)
			}
			if err != nil {
				return nil, nil, fmt.Errorf("supplementary-groups: looking up group %q: %w", spec, err)
			}
			if n, err = strconv.ParseUint(g.Gid, 10, 32); err != nil {
				continue
			}
		}
		gid := uint32(n)
		if _, dup := seen[gid]; dup {
			continue
		}
		seen[gid] = struct{}{}
		gids = append(gids, gid)
	}
	return gids, unknown, nil
}
