package release

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Secret layout (docs/07 "Release storage").
const (
	SecretType      = "piri.dev/release.v1"
	LabelOwner      = "piri.dev/owner"
	LabelRelease    = "piri.dev/release"
	LabelRevision   = "piri.dev/revision"
	LabelStatus     = "piri.dev/status"
	LabelPart       = "piri.dev/part"
	AnnotationParts = "piri.dev/parts"
	OwnerValue      = "piri"
	dataKey         = "release"

	// PartSize is the largest compressed payload one Secret holds before
	// the revision is split into parts.
	PartSize = 900 << 10
	// DefaultHistoryMax is history.max's default.
	DefaultHistoryMax = 10
	// maxPayload bounds a decompressed revision.
	maxPayload = 512 << 20
)

// ErrNotFound is returned for a release or revision that doesn't exist.
var ErrNotFound = errors.New("not found")

// SecretName returns the name of a revision's (first) Secret.
func SecretName(release string, revision int) string {
	return fmt.Sprintf("piri.release.v1.%s.v%d", release, revision)
}

func partName(release string, revision, part int) string {
	return fmt.Sprintf("%s.part-%d", SecretName(release, revision), part)
}

// Store reads and writes the revisions of releases in one namespace.
type Store struct {
	Core      kubernetes.Interface
	Namespace string
	// PartSize overrides PartSize (tests).
	PartSize int
}

func (s *Store) secrets() interface {
	Get(context.Context, string, metav1.GetOptions) (*corev1.Secret, error)
	List(context.Context, metav1.ListOptions) (*corev1.SecretList, error)
	Create(context.Context, *corev1.Secret, metav1.CreateOptions) (*corev1.Secret, error)
	Update(context.Context, *corev1.Secret, metav1.UpdateOptions) (*corev1.Secret, error)
	Delete(context.Context, string, metav1.DeleteOptions) error
} {
	return s.Core.CoreV1().Secrets(s.Namespace)
}

// History returns every revision of a release, oldest first. It returns
// an empty list for a release that doesn't exist.
func (s *Store) History(ctx context.Context, name string) ([]*Revision, error) {
	l, err := s.secrets().List(ctx, metav1.ListOptions{LabelSelector: fmt.Sprintf("%s=%s,%s=%s,!%s", LabelOwner, OwnerValue, LabelRelease, name, LabelPart)})
	if err != nil {
		return nil, err
	}
	var out []*Revision
	for i := range l.Items {
		sec := &l.Items[i]
		if sec.Type != SecretType {
			continue
		}
		r, err := s.decode(ctx, sec)
		if err != nil {
			return nil, fmt.Errorf("revision Secret %s: %w", sec.Name, err)
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Revision < out[j].Revision })
	return out, nil
}

// Get returns one revision.
func (s *Store) Get(ctx context.Context, name string, revision int) (*Revision, error) {
	sec, err := s.secrets().Get(ctx, SecretName(name, revision), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("release %s revision %d: %w", name, revision, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	return s.decode(ctx, sec)
}

func (s *Store) decode(ctx context.Context, sec *corev1.Secret) (*Revision, error) {
	data := append([]byte(nil), sec.Data[dataKey]...)
	if p := sec.Annotations[AnnotationParts]; p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 1000 {
			return nil, fmt.Errorf("invalid %s annotation %q", AnnotationParts, p)
		}
		rel, rev := sec.Labels[LabelRelease], sec.Labels[LabelRevision]
		revN, _ := strconv.Atoi(rev)
		for k := 1; k < n; k++ {
			part, err := s.secrets().Get(ctx, partName(rel, revN, k), metav1.GetOptions{})
			if err != nil {
				return nil, fmt.Errorf("part %d of %d: %w", k, n, err)
			}
			data = append(data, part.Data[dataKey]...)
		}
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(zr, maxPayload+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxPayload {
		return nil, fmt.Errorf("payload larger than %d MiB", maxPayload>>20)
	}
	var r Revision
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

func encode(r *Revision) ([]byte, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if _, err := zw.Write(raw); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (s *Store) labels(r *Revision) map[string]string {
	return map[string]string{
		LabelOwner:    OwnerValue,
		LabelRelease:  r.Name,
		LabelRevision: strconv.Itoa(r.Revision),
		LabelStatus:   string(r.Status),
	}
}

// Create writes a new revision. It fails if the revision exists.
func (s *Store) Create(ctx context.Context, r *Revision) error { return s.write(ctx, r, true) }

// Update rewrites a revision (its status, results and payload).
func (s *Store) Update(ctx context.Context, r *Revision) error { return s.write(ctx, r, false) }

func (s *Store) write(ctx context.Context, r *Revision, create bool) error {
	if r.Namespace != s.Namespace {
		return fmt.Errorf("revision of namespace %s written to store of %s", r.Namespace, s.Namespace)
	}
	data, err := encode(r)
	if err != nil {
		return err
	}
	size := s.PartSize
	if size <= 0 {
		size = PartSize
	}
	var parts [][]byte
	for len(data) > size {
		parts, data = append(parts, data[:size]), data[size:]
	}
	parts = append(parts, data)

	var old int // number of parts the existing revision has
	main := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: SecretName(r.Name, r.Revision), Namespace: s.Namespace, Labels: s.labels(r)},
		Type:       SecretType,
		Data:       map[string][]byte{dataKey: parts[0]},
	}
	if len(parts) > 1 {
		main.Annotations = map[string]string{AnnotationParts: strconv.Itoa(len(parts))}
	}
	// Parts first, so the main Secret never lists parts that don't exist.
	for k := 1; k < len(parts); k++ {
		lbl := s.labels(r)
		lbl[LabelPart] = strconv.Itoa(k)
		p := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: partName(r.Name, r.Revision, k), Namespace: s.Namespace, Labels: lbl},
			Type:       SecretType,
			Data:       map[string][]byte{dataKey: parts[k]},
		}
		if err := s.upsert(ctx, p); err != nil {
			return err
		}
	}
	if create {
		if _, err := s.secrets().Create(ctx, main, metav1.CreateOptions{}); err != nil {
			if apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("release %s revision %d already exists", r.Name, r.Revision)
			}
			return err
		}
	} else {
		cur, err := s.secrets().Get(ctx, main.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if p := cur.Annotations[AnnotationParts]; p != "" {
			old, _ = strconv.Atoi(p)
		}
		main.ResourceVersion = cur.ResourceVersion
		if _, err := s.secrets().Update(ctx, main, metav1.UpdateOptions{}); err != nil {
			return err
		}
	}
	for k := len(parts); k < old; k++ {
		if err := s.secrets().Delete(ctx, partName(r.Name, r.Revision, k), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func (s *Store) upsert(ctx context.Context, sec *corev1.Secret) error {
	_, err := s.secrets().Create(ctx, sec, metav1.CreateOptions{})
	if !apierrors.IsAlreadyExists(err) {
		return err
	}
	cur, err := s.secrets().Get(ctx, sec.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	sec.ResourceVersion = cur.ResourceVersion
	_, err = s.secrets().Update(ctx, sec, metav1.UpdateOptions{})
	return err
}

// Delete removes a revision and its parts.
func (s *Store) Delete(ctx context.Context, name string, revision int) error {
	sec, err := s.secrets().Get(ctx, SecretName(name, revision), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	n, _ := strconv.Atoi(sec.Annotations[AnnotationParts])
	if err := s.secrets().Delete(ctx, sec.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	for k := 1; k < n; k++ {
		if err := s.secrets().Delete(ctx, partName(name, revision, k), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// TrimHistory deletes the oldest revisions beyond max (docs/07
// "History"). The latest deployed revision is never deleted.
func (s *Store) TrimHistory(ctx context.Context, name string, max int) error {
	if max <= 0 {
		max = DefaultHistoryMax
	}
	revs, err := s.History(ctx, name)
	if err != nil {
		return err
	}
	keep := LatestWith(revs, StatusDeployed)
	extra := len(revs) - max
	for _, r := range revs {
		if extra <= 0 {
			break
		}
		if keep != nil && r.Revision == keep.Revision {
			continue
		}
		if err := s.Delete(ctx, name, r.Revision); err != nil {
			return err
		}
		extra--
	}
	return nil
}

// Latest returns the newest revision, or nil.
func Latest(revs []*Revision) *Revision {
	if len(revs) == 0 {
		return nil
	}
	return revs[len(revs)-1]
}

// LatestWith returns the newest revision with a status, or nil.
func LatestWith(revs []*Revision, st Status) *Revision {
	for i := len(revs) - 1; i >= 0; i-- {
		if revs[i].Status == st {
			return revs[i]
		}
	}
	return nil
}

// Summary is a release in a listing.
type Summary struct {
	Name, Namespace string
	Revision        int
	Status          Status
	// Latest is the newest revision (decoded).
	Latest *Revision
}

// List returns the releases of a namespace ("" for all namespaces), with
// their newest revision.
func List(ctx context.Context, core kubernetes.Interface, namespace string) ([]Summary, error) {
	l, err := core.CoreV1().Secrets(namespace).List(ctx, metav1.ListOptions{LabelSelector: fmt.Sprintf("%s=%s,!%s", LabelOwner, OwnerValue, LabelPart)})
	if err != nil {
		return nil, err
	}
	newest := map[string]*corev1.Secret{}
	rev := func(s *corev1.Secret) int { n, _ := strconv.Atoi(s.Labels[LabelRevision]); return n }
	for i := range l.Items {
		s := &l.Items[i]
		if s.Type != SecretType {
			continue
		}
		k := s.Namespace + "/" + s.Labels[LabelRelease]
		if cur := newest[k]; cur == nil || rev(s) > rev(cur) {
			newest[k] = s
		}
	}
	var out []Summary
	for _, s := range newest {
		st := &Store{Core: core, Namespace: s.Namespace}
		r, err := st.decode(ctx, s)
		if err != nil {
			return nil, fmt.Errorf("revision Secret %s/%s: %w", s.Namespace, s.Name, err)
		}
		out = append(out, Summary{Name: r.Name, Namespace: s.Namespace, Revision: r.Revision, Status: r.Status, Latest: r})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}
