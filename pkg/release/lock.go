package release

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"sync"
	"time"

	coordv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// DefaultLockTTL is the Lease duration (docs/07 "Locking").
const DefaultLockTTL = 2 * time.Minute

// LockName returns the Lease name of a release.
func LockName(release string) string { return "piri-lock-" + release }

// Holder returns this process's lock identity: user@host/pid.
func Holder() string {
	name := "unknown"
	if u, err := user.Current(); err == nil && u.Username != "" {
		name = u.Username
	}
	host, _ := os.Hostname()
	return fmt.Sprintf("%s@%s/%d", name, host, os.Getpid())
}

// LockedError reports a lock held by another operation.
type LockedError struct {
	Release, Namespace, Holder string
	Since                      time.Time
	Expires                    time.Time
}

func (e *LockedError) Error() string {
	return fmt.Sprintf("release %s/%s is locked by %s (since %s, expires %s unless renewed); if that operation is gone, run piri unlock %s -n %s",
		e.Namespace, e.Release, e.Holder, e.Since.UTC().Format(time.RFC3339), e.Expires.UTC().Format(time.RFC3339), e.Release, e.Namespace)
}

// Lock is a held operation lock. It's renewed in the background until
// Unlock.
type Lock struct {
	core      kubernetes.Interface
	namespace string
	name      string
	holder    string
	ttl       time.Duration

	stop chan struct{}
	done chan struct{}
	mu   sync.Mutex
	err  error
}

// LockOptions configure Acquire.
type LockOptions struct {
	Holder string        // default Holder()
	TTL    time.Duration // default DefaultLockTTL
}

// Acquire takes the lock of a release, or returns a *LockedError when
// another operation holds an unexpired Lease. An expired Lease is taken
// over.
func Acquire(ctx context.Context, core kubernetes.Interface, namespace, release string, o LockOptions) (*Lock, error) {
	if o.Holder == "" {
		o.Holder = Holder()
	}
	if o.TTL <= 0 {
		o.TTL = DefaultLockTTL
	}
	l := &Lock{core: core, namespace: namespace, name: LockName(release), holder: o.Holder, ttl: o.TTL}
	leases := core.CoordinationV1().Leases(namespace)
	now := metav1.NewMicroTime(time.Now())
	secs := int32(o.TTL / time.Second)
	if secs < 1 {
		secs = 1
	}
	spec := coordv1.LeaseSpec{HolderIdentity: &l.holder, LeaseDurationSeconds: &secs, AcquireTime: &now, RenewTime: &now}
	lease := &coordv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: l.name, Namespace: namespace, Labels: map[string]string{LabelOwner: OwnerValue, LabelRelease: release}},
		Spec:       spec,
	}
	_, err := leases.Create(ctx, lease, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		cur, gerr := leases.Get(ctx, l.name, metav1.GetOptions{})
		if gerr != nil {
			return nil, gerr
		}
		if !expired(cur, time.Now()) && holderOf(cur) != l.holder {
			le := &LockedError{Release: release, Namespace: namespace, Holder: holderOf(cur)}
			if cur.Spec.AcquireTime != nil {
				le.Since = cur.Spec.AcquireTime.Time
			}
			le.Expires = expiry(cur)
			return nil, le
		}
		cur.Spec = spec
		_, err = leases.Update(ctx, cur, metav1.UpdateOptions{})
		if apierrors.IsConflict(err) {
			return nil, &LockedError{Release: release, Namespace: namespace, Holder: "another operation (the lock changed while taking it over)"}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("taking the lock %s/%s: %w", namespace, l.name, err)
	}
	l.stop, l.done = make(chan struct{}), make(chan struct{})
	go l.renew()
	return l, nil
}

func holderOf(l *coordv1.Lease) string {
	if l.Spec.HolderIdentity == nil {
		return ""
	}
	return *l.Spec.HolderIdentity
}

func expiry(l *coordv1.Lease) time.Time {
	if l.Spec.RenewTime == nil || l.Spec.LeaseDurationSeconds == nil {
		return time.Time{}
	}
	return l.Spec.RenewTime.Add(time.Duration(*l.Spec.LeaseDurationSeconds) * time.Second)
}

func expired(l *coordv1.Lease, now time.Time) bool {
	return holderOf(l) == "" || !now.Before(expiry(l))
}

func (l *Lock) renew() {
	defer close(l.done)
	t := time.NewTicker(l.ttl / 4)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-t.C:
			ctx, cancel := context.WithTimeout(context.Background(), l.ttl/4)
			err := l.renewOnce(ctx)
			cancel()
			if err != nil {
				l.mu.Lock()
				l.err = err
				l.mu.Unlock()
			}
		}
	}
}

func (l *Lock) renewOnce(ctx context.Context) error {
	leases := l.core.CoordinationV1().Leases(l.namespace)
	cur, err := leases.Get(ctx, l.name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if holderOf(cur) != l.holder {
		return fmt.Errorf("lost the lock %s to %s", l.name, holderOf(cur))
	}
	now := metav1.NewMicroTime(time.Now())
	cur.Spec.RenewTime = &now
	_, err = leases.Update(ctx, cur, metav1.UpdateOptions{})
	return err
}

// Err returns the last renewal error (nil while the lock is held).
func (l *Lock) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

// Unlock stops renewing and deletes the Lease if this process still holds it.
func (l *Lock) Unlock(ctx context.Context) error {
	close(l.stop)
	<-l.done
	leases := l.core.CoordinationV1().Leases(l.namespace)
	cur, err := leases.Get(ctx, l.name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if holderOf(cur) != l.holder {
		return nil
	}
	err = leases.Delete(ctx, l.name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &cur.ResourceVersion}})
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		return nil
	}
	return err
}

// LockInfo describes the current Lease of a release, for piri unlock.
type LockInfo struct {
	Holder  string
	Since   time.Time
	Expires time.Time
	Expired bool
}

// Inspect returns the release's Lease, or nil if there is none.
func Inspect(ctx context.Context, core kubernetes.Interface, namespace, release string) (*LockInfo, error) {
	cur, err := core.CoordinationV1().Leases(namespace).Get(ctx, LockName(release), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	info := &LockInfo{Holder: holderOf(cur), Expires: expiry(cur), Expired: expired(cur, time.Now())}
	if cur.Spec.AcquireTime != nil {
		info.Since = cur.Spec.AcquireTime.Time
	}
	return info, nil
}

// BreakLock deletes the release's Lease regardless of its holder.
func BreakLock(ctx context.Context, core kubernetes.Interface, namespace, release string) error {
	err := core.CoordinationV1().Leases(namespace).Delete(ctx, LockName(release), metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
