package apply

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"piri.dev/piri/pkg/render"
)

// genKey is one generated key's spec, as @std//secrets.generated writes
// it, or {"from": "chart"} for a key whose value a Helm chart generated:
// the render supplies it (docs/08 "Non-deterministic charts").
type genKey struct {
	Length  int    `json:"length,omitempty"`
	Charset string `json:"charset,omitempty"`
	From    string `json:"from,omitempty"`
}

var charsets = map[string]string{
	"alnum":     "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789",
	"hex":       "0123456789abcdef",
	"base64url": "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_",
	"printable": "!#$%&()*+,-./0123456789:;<=>?@ABCDEFGHIJKLMNOPQRSTUVWXYZ[]^_abcdefghijklmnopqrstuvwxyz{|}~",
}

// generateSpec reads the piri.dev/generate annotation of a Secret.
func generateSpec(u *unstructured.Unstructured) (map[string]genKey, bool, error) {
	if u.GetKind() != "Secret" || u.GetAPIVersion() != "v1" {
		return nil, false, nil
	}
	raw, ok := u.GetAnnotations()[AnnotationGenerate]
	if !ok {
		return nil, false, nil
	}
	var spec map[string]genKey
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		return nil, true, fmt.Errorf("invalid %s annotation: %v", AnnotationGenerate, err)
	}
	for k, g := range spec {
		if g.From != "" {
			if g.From != render.GenerateFromChart || g.Length != 0 || g.Charset != "" {
				return nil, true, fmt.Errorf("%s: key %q: unknown spec %+v", AnnotationGenerate, k, g)
			}
			continue
		}
		if _, ok := charsets[g.Charset]; !ok {
			return nil, true, fmt.Errorf("%s: key %q: unknown charset %q", AnnotationGenerate, k, g.Charset)
		}
		if g.Length < 1 || g.Length > 4096 {
			return nil, true, fmt.Errorf("%s: key %q: invalid length %d", AnnotationGenerate, k, g.Length)
		}
	}
	return spec, true, nil
}

// randomString draws n characters uniformly from charset with crypto/rand.
func randomString(n int, charset string) (string, error) {
	out := make([]byte, n)
	max := big.NewInt(int64(len(charset)))
	for i := range out {
		x, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		out[i] = charset[x.Int64()]
	}
	return string(out), nil
}

// generateSecretKeys creates the keys of a generated Secret that the live
// object doesn't have; present keys are left untouched. The keys are
// applied with their own field manager, so the main apply (which never
// contains them) doesn't remove them (docs/07 "Generated secrets").
//
// It runs before the main apply: a Secret type that requires keys
// (kubernetes.io/tls needs tls.crt and tls.key) can't be created without
// them, so a missing Secret is created here with its type and the
// generated keys, and the main apply adds the rest.
func generateSecretKeys(ctx context.Context, ri dynamic.ResourceInterface, o *Obj) ([]string, error) {
	u := o.U
	spec, ok, err := generateSpec(u)
	if !ok || err != nil {
		return nil, err
	}
	var have map[string]any
	live, err := ri.Get(ctx, u.GetName(), metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return nil, err
	default:
		have, _, _ = unstructured.NestedMap(live.Object, "data")
	}
	data, created, err := generatedData(spec, have, o.Generated)
	if err != nil || len(created) == 0 {
		return nil, err
	}
	patch := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": u.GetName(), "namespace": u.GetNamespace()},
		"data":     data,
	}}
	if live == nil {
		if t, ok := u.Object["type"].(string); ok && t != "" {
			patch.Object["type"] = t
		}
	}
	if _, err := ri.Apply(ctx, u.GetName(), patch, metav1.ApplyOptions{FieldManager: GenerateManager, Force: true}); err != nil {
		return nil, fmt.Errorf("generating keys %v: %w", created, err)
	}
	return created, nil
}

// generatedData returns the data a generated Secret's keys should have:
// new values for the keys have lacks, and the present values of the
// others, so GenerateManager keeps owning keys it generated earlier.
func generatedData(spec map[string]genKey, have map[string]any, fromChart map[string][]byte) (map[string]any, []string, error) {
	var keys []string
	for k := range spec {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	data := map[string]any{}
	var created []string
	for _, k := range keys {
		if v, ok := have[k]; ok {
			data[k] = v
			continue
		}
		if spec[k].From == render.GenerateFromChart {
			v, ok := fromChart[k]
			if !ok {
				return nil, nil, fmt.Errorf("key %q of this Secret comes from its Helm chart's render, which this operation doesn't have (it applies a stored manifest); run piri apply, or piri rollback --rerender", k)
			}
			data[k] = base64.StdEncoding.EncodeToString(v)
		} else {
			v, err := randomString(spec[k].Length, charsets[spec[k].Charset])
			if err != nil {
				return nil, nil, err
			}
			data[k] = encodeB64(v)
		}
		created = append(created, k)
	}
	return data, created, nil
}

// withGeneratedPlaceholders returns a generated Secret with placeholder
// values for the keys the live object lacks, for server dry-runs: the API
// server validates required keys of typed Secrets (kubernetes.io/tls).
func withGeneratedPlaceholders(u *unstructured.Unstructured, missing []string) *unstructured.Unstructured {
	if len(missing) == 0 {
		return u
	}
	c := u.DeepCopy()
	data, _, _ := unstructured.NestedMap(c.Object, "data")
	if data == nil {
		data = map[string]any{}
	}
	for _, k := range missing {
		if _, ok := data[k]; !ok {
			data[k] = encodeB64("<generated>")
		}
	}
	_ = unstructured.SetNestedMap(c.Object, data, "data")
	return c
}

func encodeB64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
