package release

import (
	"context"
	"encoding/json"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

// The store and the lock use the dynamic client with these minimal
// shapes of Secret and Lease, not k8s.io/api's Go types: linking those
// (through the typed clientset) costs tens of MB, and piri's types come
// from the OpenAPI bundles (docs/02, M0-A1).

var (
	secretGVR = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	leaseGVR  = schema.GroupVersionResource{Group: "coordination.k8s.io", Version: "v1", Resource: "leases"}
)

type secret struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`
	Type              string            `json:"type,omitempty"`
	Data              map[string][]byte `json:"data,omitempty"`
}

type lease struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`
	Spec              leaseSpec `json:"spec"`
}

type leaseSpec struct {
	HolderIdentity       *string           `json:"holderIdentity,omitempty"`
	LeaseDurationSeconds *int32            `json:"leaseDurationSeconds,omitempty"`
	AcquireTime          *metav1.MicroTime `json:"acquireTime,omitempty"`
	RenewTime            *metav1.MicroTime `json:"renewTime,omitempty"`
}

func toUnstructured(v any) (*unstructured.Unstructured, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var obj map[string]any
	if err := json.Unmarshal(b, &obj); err != nil {
		return nil, err
	}
	return &unstructured.Unstructured{Object: obj}, nil
}

func fromUnstructured[T any](u *unstructured.Unstructured) (*T, error) {
	b, err := u.MarshalJSON()
	if err != nil {
		return nil, err
	}
	var out T
	return &out, json.Unmarshal(b, &out)
}

// typed is a ResourceInterface for one shape.
type typed[T any] struct {
	ri         dynamic.ResourceInterface
	apiVersion string
	kind       string
}

func (t typed[T]) Get(ctx context.Context, name string) (*T, error) {
	u, err := t.ri.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return fromUnstructured[T](u)
}

func (t typed[T]) List(ctx context.Context, o metav1.ListOptions) ([]*T, error) {
	l, err := t.ri.List(ctx, o)
	if err != nil {
		return nil, err
	}
	out := make([]*T, 0, len(l.Items))
	for i := range l.Items {
		x, err := fromUnstructured[T](&l.Items[i])
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, nil
}

func (t typed[T]) Create(ctx context.Context, v *T) error {
	u, err := t.encode(v)
	if err != nil {
		return err
	}
	_, err = t.ri.Create(ctx, u, metav1.CreateOptions{})
	return err
}

func (t typed[T]) Update(ctx context.Context, v *T) error {
	u, err := t.encode(v)
	if err != nil {
		return err
	}
	_, err = t.ri.Update(ctx, u, metav1.UpdateOptions{})
	return err
}

func (t typed[T]) Delete(ctx context.Context, name string, o metav1.DeleteOptions) error {
	return t.ri.Delete(ctx, name, o)
}

func (t typed[T]) encode(v *T) (*unstructured.Unstructured, error) {
	u, err := toUnstructured(v)
	if err != nil {
		return nil, err
	}
	u.SetAPIVersion(t.apiVersion)
	u.SetKind(t.kind)
	return u, nil
}

func secrets(c dynamic.Interface, ns string) typed[secret] {
	var ri dynamic.ResourceInterface = c.Resource(secretGVR)
	if ns != "" {
		ri = c.Resource(secretGVR).Namespace(ns)
	}
	return typed[secret]{ri: ri, apiVersion: "v1", kind: "Secret"}
}

func leases(c dynamic.Interface, ns string) typed[lease] {
	return typed[lease]{ri: c.Resource(leaseGVR).Namespace(ns), apiVersion: "coordination.k8s.io/v1", kind: "Lease"}
}
