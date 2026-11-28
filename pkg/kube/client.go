// Package kube connects piri to a cluster: kubeconfig selection, a dynamic
// client with REST mapping, and kube profile discovery (docs/07 "Kube
// profile at apply time").
package kube

import (
	"context"
	"errors"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Options select the cluster, as kubectl's --kubeconfig and --context do.
type Options struct {
	Kubeconfig string
	Context    string
	// Config is used instead of the kubeconfig when set (tests, embedders).
	Config *rest.Config
}

// Client talks to one cluster. It uses only the dynamic client: objects
// are unstructured throughout, typed by the OpenAPI bundles at render time.
type Client struct {
	Config  *rest.Config
	Dynamic dynamic.Interface
	// Namespace is the kubeconfig context's namespace ("default" if unset).
	Namespace string
	// Identity is the user piri runs as, from the kubeconfig ("" if unknown).
	Identity string

	disc   discoverer
	mapper restMapper
}

// New connects to the cluster the options select.
func New(o Options) (*Client, error) {
	cfg := o.Config
	ns, identity := "default", ""
	if cfg == nil {
		rules := clientcmd.NewDefaultClientConfigLoadingRules()
		if o.Kubeconfig != "" {
			rules.ExplicitPath = o.Kubeconfig
		}
		cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: o.Context})
		var err error
		if cfg, err = cc.ClientConfig(); err != nil {
			return nil, fmt.Errorf("kubeconfig: %w", err)
		}
		if n, _, err := cc.Namespace(); err == nil && n != "" {
			ns = n
		}
		if raw, err := cc.RawConfig(); err == nil {
			name := o.Context
			if name == "" {
				name = raw.CurrentContext
			}
			if c := raw.Contexts[name]; c != nil {
				identity = c.AuthInfo
			}
		}
	}
	cfg = rest.CopyConfig(cfg)
	if cfg.QPS == 0 {
		// Applies run waves in parallel and poll for readiness; client-go's
		// default of 5 QPS would throttle them.
		cfg.QPS, cfg.Burst = 50, 100
	}
	cfg.UserAgent = "piri"
	hc, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, err
	}
	base, _, err := rest.DefaultServerUrlFor(cfg)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfigAndClient(cfg, hc)
	if err != nil {
		return nil, err
	}
	return &Client{Config: cfg, Dynamic: dyn, Namespace: ns, Identity: identity, disc: discoverer{http: hc, base: base}}, nil
}

// Resource returns the client for objects of a kind, and whether the kind
// is namespaced. namespace is ignored for cluster-scoped kinds.
func (c *Client) Resource(ctx context.Context, apiVersion, kind, namespace string) (dynamic.ResourceInterface, bool, error) {
	m, err := c.Mapping(ctx, apiVersion, kind)
	if err != nil {
		return nil, false, err
	}
	if m.Namespaced {
		return c.Dynamic.Resource(m.GVR()).Namespace(namespace), true, nil
	}
	return c.Dynamic.Resource(m.GVR()), false, nil
}

// NamespaceGVR is the resource of Namespaces.
var NamespaceGVR = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}

// CreateNamespace creates a bare Namespace; one that exists is fine.
func (c *Client) CreateNamespace(ctx context.Context, name string) error {
	ns := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": name}}}
	_, err := c.Dynamic.Resource(NamespaceGVR).Create(ctx, ns, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

// IsNoMatch reports whether err says the cluster doesn't serve a kind.
func IsNoMatch(err error) bool {
	var nm *NoKindMatchError
	return errors.As(err, &nm) || (err != nil && strings.Contains(err.Error(), "no matches for kind"))
}
