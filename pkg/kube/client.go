// Package kube connects piri to a cluster: kubeconfig selection, a dynamic
// client with REST mapping, and kube profile discovery (docs/07 "Kube
// profile at apply time").
package kube

import (
	"fmt"
	"strings"
	"sync"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
)

// Options select the cluster, as kubectl's --kubeconfig and --context do.
type Options struct {
	Kubeconfig string
	Context    string
	// Config is used instead of the kubeconfig when set (tests, embedders).
	Config *rest.Config
}

// Client talks to one cluster.
type Client struct {
	Config    *rest.Config
	Core      kubernetes.Interface
	Dynamic   dynamic.Interface
	Discovery discovery.CachedDiscoveryInterface
	// Namespace is the kubeconfig context's namespace ("default" if unset).
	Namespace string
	// Identity is the user piri runs as, from the kubeconfig ("" if unknown).
	Identity string

	mu     sync.Mutex
	mapper *restmapper.DeferredDiscoveryRESTMapper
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
	core, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	disc := memory.NewMemCacheClient(core.Discovery())
	return &Client{Config: cfg, Core: core, Dynamic: dyn, Discovery: disc, Namespace: ns, Identity: identity}, nil
}

func (c *Client) restMapper() *restmapper.DeferredDiscoveryRESTMapper {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.mapper == nil {
		c.mapper = restmapper.NewDeferredDiscoveryRESTMapper(c.Discovery)
	}
	return c.mapper
}

// ResetMapping forgets cached discovery, e.g. after CRDs were installed.
func (c *Client) ResetMapping() { c.restMapper().Reset() }

// Mapping returns the REST mapping of a kind. A miss resets the discovery
// cache once, so kinds of CRDs installed earlier in the same run resolve.
func (c *Client) Mapping(apiVersion, kind string) (*meta.RESTMapping, error) {
	gv, err := schema.ParseGroupVersion(apiVersion)
	if err != nil {
		return nil, err
	}
	gk := schema.GroupKind{Group: gv.Group, Kind: kind}
	m, err := c.restMapper().RESTMapping(gk, gv.Version)
	if err != nil && meta.IsNoMatchError(err) {
		c.ResetMapping()
		m, err = c.restMapper().RESTMapping(gk, gv.Version)
	}
	return m, err
}

// Resource returns the client for objects of a kind, and whether the kind
// is namespaced. namespace is ignored for cluster-scoped kinds.
func (c *Client) Resource(apiVersion, kind, namespace string) (dynamic.ResourceInterface, bool, error) {
	m, err := c.Mapping(apiVersion, kind)
	if err != nil {
		return nil, false, err
	}
	if m.Scope.Name() == meta.RESTScopeNameNamespace {
		return c.Dynamic.Resource(m.Resource).Namespace(namespace), true, nil
	}
	return c.Dynamic.Resource(m.Resource), false, nil
}

// IsNoMatch reports whether err says the cluster doesn't serve a kind.
func IsNoMatch(err error) bool {
	return meta.IsNoMatchError(err) || (err != nil && strings.Contains(err.Error(), "no matches for kind"))
}
