package apply

import (
	"fmt"
	"io"
	"strings"
)

// PrintPlan writes a plan grouped by phase (docs/07 "Plan & diff"):
// "+" create, "~" update with a unified diff, "±" delete and recreate,
// "-" delete (prune).
func (c *Config) PrintPlan(w io.Writer, p *Plan, d *Desired) {
	if w == nil {
		return
	}
	pkg := p.Package.Name
	if p.Package.Version != "" {
		pkg += "@" + p.Package.Version
	}
	fmt.Fprintf(w, "Plan: %s release %s in namespace %s", p.Operation, p.Release, p.Namespace)
	if p.Revision > 0 {
		fmt.Fprintf(w, " (revision %d)", p.Revision)
	}
	if pkg != "" {
		fmt.Fprintf(w, ", package %s", pkg)
	}
	fmt.Fprintln(w)
	if !p.Server {
		fmt.Fprintln(w, "  (client-side plan: compared with the previous revision, no server dry-run)")
	}
	if p.CreateNamespace {
		fmt.Fprintf(w, "  + Namespace %s (--create-namespace; not part of the release)\n", p.Namespace)
	}
	for _, ph := range p.Phases {
		if len(ph.Items) == 0 {
			continue
		}
		kind := ""
		if ph.Info.Ephemeral() {
			kind = ", ephemeral: cleanup " + ph.Info.Cleanup
		}
		if !ph.Runs {
			fmt.Fprintf(w, "phase %s (order %d): not run on %s\n", ph.Info.Name, ph.Info.Order, p.Operation)
			continue
		}
		fmt.Fprintf(w, "phase %s (order %d, wait %s%s)\n", ph.Info.Name, ph.Info.Order, ph.Info.Wait, kind)
		unchanged := 0
		for _, it := range ph.Items {
			if it.Action == ActionUnchanged && it.Err == nil && len(it.genNew) == 0 && !it.Adopt {
				unchanged++
				continue
			}
			printItem(w, it)
		}
		if unchanged > 0 {
			fmt.Fprintf(w, "  = %d unchanged\n", unchanged)
		}
	}
	if len(p.Prune) > 0 {
		fmt.Fprintln(w, "prune")
		for _, pi := range p.Prune {
			if pi.Skip != "" {
				fmt.Fprintf(w, "  . %s kept: %s\n", pi.Entry, pi.Skip)
			} else {
				fmt.Fprintf(w, "  - %s\n", pi.Entry)
			}
		}
	}
	n := p.Counts()
	fmt.Fprintf(w, "Summary: %d to create, %d to update, %d to replace, %d to recreate, %d to delete, %d unchanged\n",
		n[ActionCreate], n[ActionUpdate], n[ActionReplace], n[ActionRecreate], p.PruneCount(), n[ActionUnchanged])
}

func printItem(w io.Writer, it *Item) {
	sym := map[Action]string{ActionCreate: "+", ActionUpdate: "~", ActionReplace: "±", ActionRecreate: "±", ActionUnchanged: "="}[it.Action]
	if it.Err != nil {
		sym = "!"
	}
	line := fmt.Sprintf("  %s %s", sym, it.Obj.Ref())
	var tags []string
	switch it.Action {
	case ActionReplace:
		tags = append(tags, "delete and recreate: immutable fields changed")
	case ActionRecreate:
		tags = append(tags, "delete and recreate")
	}
	if it.Adopt {
		if it.Owner != "" {
			tags = append(tags, "adopt from release "+it.Owner)
		} else {
			tags = append(tags, "adopt existing object")
		}
	}
	tags = append(tags, it.Notes...)
	if len(tags) > 0 {
		line += " (" + strings.Join(tags, "; ") + ")"
	}
	fmt.Fprintln(w, line)
	if it.Err != nil {
		fmt.Fprintf(w, "      error: %v\n", it.Err)
	}
	for _, cf := range it.Conflicts {
		fmt.Fprintf(w, "      conflict: %s is owned by %q\n", cf.Field, cf.Manager)
	}
	for _, im := range it.Immutable {
		fmt.Fprintf(w, "      immutable: %s\n", im)
	}
	if it.Diff != "" {
		for _, l := range strings.Split(strings.TrimSuffix(it.Diff, "\n"), "\n") {
			fmt.Fprintf(w, "      %s\n", l)
		}
	}
}
