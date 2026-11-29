package inventory

import (
	"context"
	"fmt"
	"sort"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// CordonedHosts reports which of the named INFRASTRUCTURE nodes are cordoned
// or draining.
//
// Read with the given reader directly rather than through the manager's cache
// on purpose: a cached Get would start a cluster-wide Node informer and so
// require list+watch on every Node in the infrastructure cluster. A pool holds
// a handful of host nodes and is reconciled every couple of minutes, so a
// direct Get of each named node costs nothing measurable and keeps the grant at
// `nodes: get`. The whole point of the drain signal is that it does not buy
// itself broad rights.
//
// A node that has gone missing is not an error and not "cordoned": the cell's
// host disappearing is a different fault, already reported through the cell's
// own phase. Any other read failure IS returned, because the caller must be
// able to tell "nothing is draining" from "I could not look" — reporting the
// first as the second is how a drain goes unnoticed.
func CordonedHosts(ctx context.Context, r client.Reader, nodes []string) (map[string]bool, error) {
	out := make(map[string]bool, len(nodes))
	for _, name := range dedupe(nodes) {
		var node corev1.Node
		if err := r.Get(ctx, types.NamespacedName{Name: name}, &node); err != nil {
			if client.IgnoreNotFound(err) == nil {
				continue
			}
			return nil, fmt.Errorf("reading infrastructure node %q: %w", name, err)
		}
		out[name] = node.Spec.Unschedulable
	}
	return out, nil
}

// dedupe returns the non-empty names once each, in a stable order so that a
// condition message does not churn between reconciles.
func dedupe(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
