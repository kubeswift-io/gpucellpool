package controller

import (
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	cellsv1alpha1 "github.com/kubeswift-io/gpucellpool/api/v1alpha1"
	"github.com/kubeswift-io/gpucellpool/internal/capacity"
	"github.com/kubeswift-io/gpucellpool/internal/provisioner"
)

func TestCountCells(t *testing.T) {
	total, ready, creating, draining, failed := CountCells([]cellsv1alpha1.CellStatus{
		{Phase: cellsv1alpha1.CellPhaseReady},
		{Phase: cellsv1alpha1.CellPhaseReady},
		{Phase: cellsv1alpha1.CellPhaseBooting},
		{Phase: cellsv1alpha1.CellPhaseDraining},
		{Phase: cellsv1alpha1.CellPhaseFailed},
	})
	if total != 5 || ready != 2 || creating != 1 || draining != 1 || failed != 1 {
		t.Errorf("got %d/%d/%d/%d/%d", total, ready, creating, draining, failed)
	}
}

func TestWorkloadCapacityStatusPublishesComputeOnlyWhenHomogeneous(t *testing.T) {
	obs := metav1.Now()

	homo := WorkloadCapacityStatus("HAMi", "DevicePlugin", capacity.Capacity{
		Devices: 2, Homogeneous: true,
		MemoryTotalMiB: 16384, MemoryAllocatedMiB: 6000,
		ComputeTotal: 200, ComputeAllocated: 60,
		ByModel: []capacity.ModelCapacity{{Model: "NVIDIA GeForce GTX 1080", Devices: 2,
			MemoryTotalMiB: 16384, MemoryAllocatedMiB: 6000, ComputeTotal: 200, ComputeAllocated: 60}},
	}, obs)

	if homo.GPUCompute == nil || homo.GPUCompute.Available != 140 {
		t.Errorf("GPUCompute = %+v, want available 140", homo.GPUCompute)
	}
	// 16384 MiB - 6000 MiB = 10384 MiB available.
	if got := homo.GPUMemory.Available.Value(); got != 10384*1024*1024 {
		t.Errorf("memory available = %d bytes", got)
	}
	if len(homo.ByModel) != 1 || homo.ByModel[0].Compute.Total != 200 {
		t.Errorf("ByModel = %+v", homo.ByModel)
	}

	hetero := WorkloadCapacityStatus("HAMi", "DevicePlugin", capacity.Capacity{
		Devices: 2, Homogeneous: false,
		MemoryTotalMiB: 54260, MemoryAllocatedMiB: 0,
		ComputeTotal: 200,
		ByModel: []capacity.ModelCapacity{
			{Model: "NVIDIA GeForce GTX 1080", Devices: 1, MemoryTotalMiB: 8192, ComputeTotal: 100},
			{Model: "NVIDIA L40S", Devices: 1, MemoryTotalMiB: 46068, ComputeTotal: 100},
		},
	}, obs)

	// 100 cores of a GTX 1080 and 100 of an L40S are not 200 of anything.
	if hetero.GPUCompute != nil {
		t.Errorf("published a pool-wide compute aggregate for a mixed-model pool: %+v", hetero.GPUCompute)
	}
	// Memory stays valid: bytes are commensurable.
	if hetero.GPUMemory == nil || hetero.GPUMemory.Total.Value() != 54260*1024*1024 {
		t.Errorf("GPUMemory = %+v", hetero.GPUMemory)
	}
	if len(hetero.ByModel) != 2 {
		t.Errorf("ByModel = %+v, want per-model detail to remain authoritative", hetero.ByModel)
	}
}

func conditionOf(conds []metav1.Condition, t string) *metav1.Condition {
	return meta.FindStatusCondition(conds, t)
}

func TestComputeConditionsLocalisesTheFault(t *testing.T) {
	base := ConditionInput{
		Generation:        3,
		Desired:           2,
		Ready:             2,
		WorkloadReachable: true,
		ProviderHealth:    capacity.Health{Ready: true, Reason: cellsv1alpha1.ReasonHAMiDetected},
		CapacityKnown:     true,
		Capacity: capacity.Capacity{
			Devices: 2, Homogeneous: true,
			MemoryTotalMiB: 16384, MemoryAllocatedMiB: 6000,
			ComputeTotal: 200, ComputeAllocated: 60,
		},
	}
	free := 1
	base.FreeGPUs = &free

	t.Run("all good", func(t *testing.T) {
		conds := ComputeConditions(base)
		for _, want := range []string{
			cellsv1alpha1.ConditionReady,
			cellsv1alpha1.ConditionWorkloadClusterReachable,
			cellsv1alpha1.ConditionCapacityProviderReady,
			cellsv1alpha1.ConditionCapacityAvailable,
			cellsv1alpha1.ConditionPhysicalGPUsAvailable,
		} {
			c := conditionOf(conds, want)
			if c == nil || c.Status != metav1.ConditionTrue {
				t.Errorf("%s = %+v, want True", want, c)
			}
			if c != nil && c.ObservedGeneration != 3 {
				t.Errorf("%s observedGeneration = %d", want, c.ObservedGeneration)
			}
		}
	})

	t.Run("unreachable drags Ready down and names itself", func(t *testing.T) {
		in := base
		in.WorkloadReachable = false
		in.WorkloadReason = cellsv1alpha1.ReasonCredentialInvalid
		conds := ComputeConditions(in)

		if c := conditionOf(conds, cellsv1alpha1.ConditionWorkloadClusterReachable); c.Status != metav1.ConditionFalse ||
			c.Reason != cellsv1alpha1.ReasonCredentialInvalid {
			t.Errorf("reachable = %+v, want False/CredentialInvalid", c)
		}
		if c := conditionOf(conds, cellsv1alpha1.ConditionReady); c.Status != metav1.ConditionFalse {
			t.Error("Ready stayed True while the workload cluster was unreachable")
		}
	})

	t.Run("provider degraded blocks Ready even with all cells counted", func(t *testing.T) {
		in := base
		in.ProviderHealth = capacity.Health{Ready: false, Reason: cellsv1alpha1.ReasonRegistrationUnparseable, Message: "bad json"}
		conds := ComputeConditions(in)
		ready := conditionOf(conds, cellsv1alpha1.ConditionReady)
		if ready.Status != metav1.ConditionFalse || ready.Reason != cellsv1alpha1.ReasonRegistrationUnparseable {
			t.Errorf("Ready = %+v, want False carrying the provider's reason", ready)
		}
	})

	t.Run("capacity unknown is not zero", func(t *testing.T) {
		in := base
		in.CapacityKnown = false
		c := conditionOf(ComputeConditions(in), cellsv1alpha1.ConditionCapacityAvailable)
		if c.Status != metav1.ConditionFalse || c.Reason != cellsv1alpha1.ReasonCapacityUnknown {
			t.Errorf("got %+v, want False/Unknown", c)
		}
	})

	t.Run("saturated", func(t *testing.T) {
		in := base
		in.Capacity.MemoryAllocatedMiB = in.Capacity.MemoryTotalMiB
		c := conditionOf(ComputeConditions(in), cellsv1alpha1.ConditionCapacityAvailable)
		if c.Status != metav1.ConditionFalse || c.Reason != cellsv1alpha1.ReasonSaturated {
			t.Errorf("got %+v, want False/Saturated", c)
		}
	})

	t.Run("no free GPU is only a fault when a cell wants one", func(t *testing.T) {
		zero := 0
		in := base
		in.FreeGPUs = &zero

		// A satisfied pool on a saturated cluster is not broken.
		if c := conditionOf(ComputeConditions(in), cellsv1alpha1.ConditionPhysicalGPUsAvailable); c.Status != metav1.ConditionTrue {
			t.Errorf("flagged a fault with no cell waiting: %+v", c)
		}

		in.CellsWaitingForGPU = 1
		c := conditionOf(ComputeConditions(in), cellsv1alpha1.ConditionPhysicalGPUsAvailable)
		if c.Status != metav1.ConditionFalse || c.Reason != cellsv1alpha1.ReasonInsufficientGPUs {
			t.Errorf("got %+v, want False/InsufficientPhysicalGPU", c)
		}
	})

	t.Run("a pool that cannot even create a cell yet still reports the shortage", func(t *testing.T) {
		// The commonest shape of this failure: desired > 0, no cell objects exist
		// because the pre-flight refused to create them.
		zero := 0
		in := base
		in.FreeGPUs = &zero
		in.CellsWaitingForGPU = 0
		in.Membership = MembershipPlan{Stalled: true, Reason: cellsv1alpha1.ReasonInsufficientGPUs}
		c := conditionOf(ComputeConditions(in), cellsv1alpha1.ConditionPhysicalGPUsAvailable)
		if c.Status != metav1.ConditionFalse || c.Reason != cellsv1alpha1.ReasonInsufficientGPUs {
			t.Errorf("got %+v, want False/InsufficientPhysicalGPU", c)
		}
	})

	t.Run("unknown free count does not invent a fault", func(t *testing.T) {
		in := base
		in.FreeGPUs = nil
		in.CellsWaitingForGPU = 1
		c := conditionOf(ComputeConditions(in), cellsv1alpha1.ConditionPhysicalGPUsAvailable)
		if c.Status != metav1.ConditionTrue || c.Reason != cellsv1alpha1.ReasonCapacityUnknown {
			t.Errorf("got %+v, want True/Unknown", c)
		}
	})

	t.Run("a stalled pool is not Progressing and says why", func(t *testing.T) {
		in := base
		in.Progressing = true
		in.Membership = MembershipPlan{Stalled: true, Reason: cellsv1alpha1.ReasonInsufficientGPUs, Message: "no free GPU"}
		c := conditionOf(ComputeConditions(in), cellsv1alpha1.ConditionProgressing)
		if c.Status != metav1.ConditionFalse || c.Reason != cellsv1alpha1.ReasonInsufficientGPUs || c.Message != "no free GPU" {
			t.Errorf("got %+v", c)
		}
	})
}

func TestApplyConditionsPreservesTransitionTimes(t *testing.T) {
	old := metav1.NewTime(now.Add(-time.Hour))
	existing := []metav1.Condition{{
		Type: cellsv1alpha1.ConditionReady, Status: metav1.ConditionTrue,
		Reason: cellsv1alpha1.ReasonAllCellsReady, LastTransitionTime: old,
	}}
	merged := ApplyConditions(existing, []metav1.Condition{{
		Type: cellsv1alpha1.ConditionReady, Status: metav1.ConditionTrue,
		Reason: cellsv1alpha1.ReasonAllCellsReady, Message: "still fine",
	}})
	got := conditionOf(merged, cellsv1alpha1.ConditionReady)
	if !got.LastTransitionTime.Equal(&old) {
		t.Errorf("LastTransitionTime moved on an unchanged status: %v -> %v", old, got.LastTransitionTime)
	}
	if got.Message != "still fine" {
		t.Errorf("message not updated: %q", got.Message)
	}
}

// The Ready condition used to be measured against spec.replicas, which is not the
// target once autoscaling is on — so it was wrong in both directions.
func TestReadyIsMeasuredAgainstTheScalingTarget(t *testing.T) {
	base := ConditionInput{
		WorkloadReachable: true,
		ProviderHealth:    capacity.Health{Ready: true},
		CapacityKnown:     true,
		Capacity:          capacity.Capacity{Devices: 2, Homogeneous: true, MemoryTotalMiB: 16384},
	}

	// Autoscaled up to 2 and both Ready: the pool is healthy even though
	// spec.replicas still says 1.
	in := base
	in.Desired, in.Ready = 2, 2
	if c := meta.FindStatusCondition(ComputeConditions(in), cellsv1alpha1.ConditionReady); c == nil ||
		c.Status != metav1.ConditionTrue {
		t.Errorf("Ready = %+v, want True for a healthy autoscaled pool", c)
	}

	// Genuinely short of the target: still False, and the numbers must be the ones
	// being aimed at.
	in.Ready = 1
	c := meta.FindStatusCondition(ComputeConditions(in), cellsv1alpha1.ConditionReady)
	if c == nil || c.Status != metav1.ConditionFalse || c.Reason != cellsv1alpha1.ReasonCellsNotReady {
		t.Fatalf("Ready = %+v, want False/CellsNotReady", c)
	}
	if !strings.Contains(c.Message, "1 of 2") {
		t.Errorf("message = %q, want it to quote the scaling target", c.Message)
	}
}

func TestAnEmptyPoolByDesignIsNotBroken(t *testing.T) {
	in := ConditionInput{
		WorkloadReachable: true,
		ProviderHealth:    capacity.Health{Ready: true},
		CapacityKnown:     true,
		Capacity:          capacity.Capacity{Devices: 0, Homogeneous: true},
		Desired:           0,
		Ready:             0,
	}
	conds := ComputeConditions(in)

	ready := meta.FindStatusCondition(conds, cellsv1alpha1.ConditionReady)
	if ready == nil || ready.Status != metav1.ConditionTrue {
		t.Fatalf("Ready = %+v, want True: the pool holds what was asked of it", ready)
	}
	if ready.Reason != cellsv1alpha1.ReasonScaledToZero {
		t.Errorf("Ready reason = %q, want ScaledToZero", ready.Reason)
	}

	// No capacity is honest — a workload cannot run right now — but it is not
	// "unknown", and the reason must not read as a fault.
	cap0 := meta.FindStatusCondition(conds, cellsv1alpha1.ConditionCapacityAvailable)
	if cap0 == nil || cap0.Status != metav1.ConditionFalse ||
		cap0.Reason != cellsv1alpha1.ReasonScaledToZero {
		t.Errorf("CapacityAvailable = %+v, want False/ScaledToZero", cap0)
	}
}

// readyOnce is a latch, which is what the API documents and what both its
// readers assume.
//
// It used to be set only from the current decision, so it cleared the moment a
// cell left Ready — a mirror of "is Ready now". That defeated the two things
// built on it: the startup metric guard (`!prev.ReadyOnce`) admitted a second
// observation after any regression, measured from the guest's creation, so a
// day-old cell that blipped contributed a ~24h "startup"; and
// suspectCredentialFailures' skip was unreachable, because a row in Failed could
// never carry the flag it tests.
func TestReadyOnceIsALatchAcrossARegression(t *testing.T) {
	now := time.Now()
	r := &GPUCellPoolReconciler{Clock: func() time.Time { return now }}
	outer := provisioner.OuterState{UID: "uid-1", Exists: true, Provisioned: true}

	ready := r.cellStatus(cellsv1alpha1.CellStatus{Name: "p-0", Index: 0},
		"p", "ns", "p-0", 0, outer, Observation{},
		Decision{Phase: cellsv1alpha1.CellPhaseReady})
	if !ready.ReadyOnce {
		t.Fatal("readyOnce not set when the cell reached Ready")
	}

	// HAMi's device plugin restarting is enough to drop a healthy cell back here.
	regressed := r.cellStatus(ready, "p", "ns", "p-0", 0, outer, Observation{},
		Decision{Phase: cellsv1alpha1.CellPhaseAwaitingGPUCapacity,
			Reason: cellsv1alpha1.ReasonGPUNotAdvertised, Message: "plugin restarting"})
	if !regressed.ReadyOnce {
		t.Error("readyOnce cleared by a regression; it records that the cell ever joined")
	}

	failed := r.cellStatus(regressed, "p", "ns", "p-0", 0, outer, Observation{},
		Decision{Phase: cellsv1alpha1.CellPhaseFailed,
			Reason: cellsv1alpha1.ReasonNodeNeverRegistered, Message: "gone"})
	if !failed.ReadyOnce {
		t.Error("readyOnce cleared by a failure")
	}

	// Which is what makes the suspect-credential skip mean anything: a cell that
	// demonstrably joined is not evidence against the join credential.
	if n := suspectCredentialFailures([]cellsv1alpha1.CellStatus{failed}); n != 0 {
		t.Errorf("a formerly-Ready cell counted as credential evidence: %d", n)
	}
	fresh := failed
	fresh.ReadyOnce = false // a replacement starts a new incarnation
	if n := suspectCredentialFailures([]cellsv1alpha1.CellStatus{fresh}); n != 1 {
		t.Errorf("a cell that never joined was not counted: %d", n)
	}
}

// A cordoned infrastructure node under a cell must be REPORTED, because the
// drain that cordoned it cannot finish by itself: the cell is pinned, KubeSwift
// answers the launcher pod's eviction with 429 and no drain marker, and
// `kubectl drain` then retries forever. Before this condition was computed the
// pool said nothing at all — the constant existed and was never set, while two
// documents claimed the signal was there.
func TestCellDrainRequestedReportsACordonedHostAndNamesWhatToDo(t *testing.T) {
	base := ConditionInput{
		Generation:        1,
		Desired:           2,
		Ready:             2,
		WorkloadReachable: true,
		ProviderHealth:    capacity.Health{Ready: true},
		CapacityKnown:     true,
		Capacity:          capacity.Capacity{Devices: 2, Homogeneous: true, MemoryTotalMiB: 100},
	}

	t.Run("nothing cordoned is asserted, not omitted", func(t *testing.T) {
		in := base
		in.HostDrain = HostDrain{Known: true}

		c := conditionOf(ComputeConditions(in), cellsv1alpha1.ConditionCellDrainRequested)
		if c == nil {
			t.Fatal("CellDrainRequested absent; an operator watching a drain needs the negative asserted")
		}
		if c.Status != metav1.ConditionFalse || c.Reason != cellsv1alpha1.ReasonHostNodesSchedulable {
			t.Errorf("got %s/%s, want False/HostNodesSchedulable", c.Status, c.Reason)
		}
	})

	t.Run("a cordoned host is True and says what to do", func(t *testing.T) {
		in := base
		in.HostDrain = HostDrain{
			Known:    true,
			Cordoned: map[string][]string{"host-b": {"cells-1"}},
		}

		c := conditionOf(ComputeConditions(in), cellsv1alpha1.ConditionCellDrainRequested)
		if c == nil || c.Status != metav1.ConditionTrue {
			t.Fatalf("got %+v, want True", c)
		}
		if c.Reason != cellsv1alpha1.ReasonHostNodeCordoned {
			t.Errorf("reason = %q", c.Reason)
		}
		// The message has to carry both halves: which cell is stuck, and that the
		// drain needs a human. A bare "node cordoned" sends the operator looking
		// at the node, which is not where the fix is.
		for _, want := range []string{"host-b", "cells-1", "delete the cell"} {
			if !strings.Contains(c.Message, want) {
				t.Errorf("message %q missing %q", c.Message, want)
			}
		}
	})

	t.Run("unreadable Nodes are not reported as nothing draining", func(t *testing.T) {
		in := base
		in.HostDrain = HostDrain{Known: false}

		c := conditionOf(ComputeConditions(in), cellsv1alpha1.ConditionCellDrainRequested)
		if c == nil || c.Status != metav1.ConditionFalse {
			t.Fatalf("got %+v, want False", c)
		}
		// The distinction is the whole point: a chart upgrade that did not re-apply
		// the ClusterRole must not look like a quiet cluster.
		if c.Reason != cellsv1alpha1.ReasonHostDrainUnknown {
			t.Errorf("reason = %q, want HostDrainUnknown", c.Reason)
		}
		if !strings.Contains(c.Message, "nodes: get") {
			t.Errorf("message %q does not name the missing grant", c.Message)
		}
	})

	t.Run("the message is stable across reconciles", func(t *testing.T) {
		in := base
		in.HostDrain = HostDrain{
			Known: true,
			Cordoned: map[string][]string{
				"host-b": {"cells-3", "cells-1"},
				"host-a": {"cells-2"},
			},
		}
		first := conditionOf(ComputeConditions(in), cellsv1alpha1.ConditionCellDrainRequested).Message
		for i := 0; i < 20; i++ {
			// Map iteration order is randomised per range, so an unsorted render
			// would rewrite the pool's status every two minutes forever.
			if got := conditionOf(ComputeConditions(in), cellsv1alpha1.ConditionCellDrainRequested).Message; got != first {
				t.Fatalf("message churned:\n%q\n%q", first, got)
			}
		}
		if !strings.Contains(first, "host-a holds cells-2") {
			t.Errorf("message %q lost its per-node detail", first)
		}
	})
}
