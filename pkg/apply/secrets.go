package apply

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
)

// genKey is one generated key's spec, as @std//secrets.generated writes it.
type genKey struct {
	Length  int    `json:"length"`
	Charset string `json:"charset"`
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
// object doesn't have. Present keys are left untouched. The keys are
// applied with their own field manager, so the main apply (which never
// contains them) doesn't remove them (docs/07 "Generated secrets").
func generateSecretKeys(ctx context.Context, ri dynamic.ResourceInterface, u *unstructured.Unstructured) ([]string, error) {
	spec, ok, err := generateSpec(u)
	if !ok || err != nil {
		return nil, err
	}
	live, err := ri.Get(ctx, u.GetName(), metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	have, _, _ := unstructured.NestedMap(live.Object, "data")
	data := map[string]any{}
	var keys []string
	for k := range spec {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var created []string
	for _, k := range keys {
		if _, ok := have[k]; ok {
			continue
		}
		v, err := randomString(spec[k].Length, charsets[spec[k].Charset])
		if err != nil {
			return nil, err
		}
		data[k] = encodeB64(v)
		created = append(created, k)
	}
	if len(created) == 0 {
		return nil, nil
	}
	// Keys generated earlier stay in the patch, so this manager keeps
	// owning them.
	for _, k := range keys {
		if _, ok := data[k]; !ok {
			if v, ok := have[k]; ok {
				data[k] = v
			}
		}
	}
	patch := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": u.GetName(), "namespace": u.GetNamespace()},
		"data":     data,
	}}
	if _, err := ri.Apply(ctx, u.GetName(), patch, metav1.ApplyOptions{FieldManager: GenerateManager, Force: true}); err != nil {
		return nil, fmt.Errorf("generating keys %v: %w", created, err)
	}
	return created, nil
}

func encodeB64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
