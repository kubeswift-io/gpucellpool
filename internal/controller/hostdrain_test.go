package controller

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	cellsv1alpha1 "github.com/kubeswift-io/gpucellpool/api/v1alpha1"
)

// End to end, against a real outer apiserver: cordoning the infrastructure node
// under a cell must surface on the pool.
//
// This is the signal a human needs and could not get. `kubectl drain` on that
// node will retry every few seconds forever — KubeSwift answers the eviction of
// a pinned guest's launcher pod with 429 and no drain marker — and until this
// condition existed nothing in either cluster said why, because
// CellDrainRequested was a declared constant that was never set.
func TestCordoningACellsHostSurfacesOnThePool(t *testing.T) {
	f := newFixture(t, nil)

	// A cell exists and KubeSwift has placed it on a host.
	f.reconcile()
	f.hostNode("host-"+randSuffix(t.Name()), false)
	host := f.hostNodes[0]
	f.stampGuestRunning("cells-0", "10.77.0.10", "0000:01:00.0", host)
	f.reconcile()

	pool := f.getPool()
	if c := f.condition(pool, cellsv1alpha1.ConditionCellDrainRequested); c == nil ||
		c.Status != metav1.ConditionFalse || c.Reason != cellsv1alpha1.ReasonHostNodesSchedulable {
		t.Fatalf("before the cordon: %+v, want False/HostNodesSchedulable", c)
	}

	// Now someone drains that node.
	f.cordonHost(host)
	f.reconcile()

	pool = f.getPool()
	c := f.condition(pool, cellsv1alpha1.ConditionCellDrainRequested)
	if c == nil || c.Status != metav1.ConditionTrue {
		t.Fatalf("after the cordon: %+v, want True", c)
	}
	if c.Reason != cellsv1alpha1.ReasonHostNodeCordoned {
		t.Errorf("reason = %q, want HostNodeCordoned", c.Reason)
	}
	for _, want := range []string{host, "cells-0", "delete the cell"} {
		if !strings.Contains(c.Message, want) {
			t.Errorf("message %q missing %q", c.Message, want)
		}
	}

	// Uncordoning clears it: the condition tracks the node, it does not latch.
	// A latch would be wrong here — the operator may well cancel the drain, and a
	// pool stuck reporting a drain nobody is doing is the same class of lie as
	// reporting none while one is underway.
	f.uncordonHost(host)
	f.reconcile()

	if c := f.condition(f.getPool(), cellsv1alpha1.ConditionCellDrainRequested); c == nil ||
		c.Status != metav1.ConditionFalse {
		t.Errorf("after uncordon: %+v, want False", c)
	}
}

// A pool whose cells have no host yet (nothing created, or nothing placed) is a
// known-empty answer, not an unreadable one.
func TestAPoolWithNoPlacedCellsReportsNoDrainRatherThanUnknown(t *testing.T) {
	f := newFixture(t, nil)
	f.reconcile()

	c := f.condition(f.getPool(), cellsv1alpha1.ConditionCellDrainRequested)
	if c == nil || c.Status != metav1.ConditionFalse {
		t.Fatalf("got %+v, want False", c)
	}
	if c.Reason != cellsv1alpha1.ReasonHostNodesSchedulable {
		t.Errorf("reason = %q, want HostNodesSchedulable (not Unknown: there is nothing to read)", c.Reason)
	}
}
