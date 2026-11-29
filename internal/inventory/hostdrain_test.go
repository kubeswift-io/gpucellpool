package inventory

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func hostNode(name string, cordoned bool) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       corev1.NodeSpec{Unschedulable: cordoned},
	}
}

func nodeScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatalf("scheme: %v", err)
	}
	return s
}

func TestCordonedHostsReadsOnlyTheNamedNodes(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(nodeScheme(t)).WithObjects(
		hostNode("host-a", false),
		hostNode("host-b", true),
		hostNode("host-elsewhere", true),
	).Build()

	got, err := CordonedHosts(context.Background(), c, []string{"host-a", "host-b", "host-a"})
	if err != nil {
		t.Fatalf("CordonedHosts: %v", err)
	}
	// host-elsewhere is cordoned but belongs to no cell of this pool: a pool must
	// not report a drain it is not subject to.
	if len(got) != 2 || got["host-a"] || !got["host-b"] {
		t.Errorf("got %v, want {host-a:false, host-b:true}", got)
	}
}

// A host that has vanished is a different fault, reported by the cell's own
// phase. Treating it as cordoned would put the pool into a drain it is not in.
func TestCordonedHostsSkipsAMissingNode(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(nodeScheme(t)).WithObjects(
		hostNode("host-a", true),
	).Build()

	got, err := CordonedHosts(context.Background(), c, []string{"host-a", "host-gone"})
	if err != nil {
		t.Fatalf("CordonedHosts: %v", err)
	}
	if _, present := got["host-gone"]; present {
		t.Errorf("a missing node appeared in the result: %v", got)
	}
	if !got["host-a"] {
		t.Errorf("got %v, want host-a cordoned", got)
	}
}

// The contract that matters on upgrade: without `nodes: get` the read fails, and
// the caller must be able to tell that from a quiet cluster. Swallowing this
// would report every pool as "nothing draining" forever.
func TestCordonedHostsReturnsTheErrorRatherThanAnEmptyAnswer(t *testing.T) {
	forbidden := fake.NewClientBuilder().WithScheme(nodeScheme(t)).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
				return apierrors.NewForbidden(
					schema.GroupResource{Resource: "nodes"}, "host-a", errors.New("nodes is forbidden"))
			},
		}).Build()

	got, err := CordonedHosts(context.Background(), forbidden, []string{"host-a"})
	if err == nil {
		t.Fatalf("got %v with no error; an unreadable Node must not read as schedulable", got)
	}
	if got != nil {
		t.Errorf("got %v alongside the error, want nil", got)
	}
}
