package helmcompat

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
)

// The Helm SDK reports some problems through the global slog logger (a
// dependency condition that isn't a bool, a missing required value). To
// attribute them to the chart instead of printing them to stderr, renders
// are serialized and the default logger is swapped for one that collects
// warnings while the engine runs. Library users who log through slog
// concurrently with a chart render will see those records collected too
// (only warnings and errors; the rest is dropped).
var logMu sync.Mutex

type collector struct {
	mu    sync.Mutex
	msgs  []string
	attrs []slog.Attr
}

func (c *collector) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }

func (c *collector) Handle(_ context.Context, r slog.Record) error {
	var parts []string
	for _, a := range c.attrs {
		parts = append(parts, a.String())
	}
	r.Attrs(func(a slog.Attr) bool {
		parts = append(parts, a.String())
		return true
	})
	msg := r.Message
	if len(parts) > 0 {
		msg += " (" + strings.Join(parts, ", ") + ")"
	}
	c.mu.Lock()
	c.msgs = append(c.msgs, msg)
	c.mu.Unlock()
	return nil
}

func (c *collector) WithAttrs(as []slog.Attr) slog.Handler {
	return &collector{attrs: append(append([]slog.Attr(nil), c.attrs...), as...)}
}

func (c *collector) WithGroup(string) slog.Handler { return c }

// withLogs runs fn with Helm's log records collected, and returns them as
// warnings about the chart (deduplicated, sorted).
func withLogs(label string, fn func() error) ([]string, error) {
	logMu.Lock()
	defer logMu.Unlock()
	c := &collector{}
	prev := slog.Default()
	slog.SetDefault(slog.New(c))
	err := fn()
	slog.SetDefault(prev)
	seen := map[string]bool{}
	var out []string
	for _, m := range c.msgs {
		w := fmt.Sprintf("Helm chart %s: %s", label, m)
		if !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	sort.Strings(out)
	return out, err
}
