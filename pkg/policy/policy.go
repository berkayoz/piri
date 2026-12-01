// Package policy runs piri's built-in policy rules against normalized
// objects (docs/06 "Policy"). Rules have stable IDs so consumers can
// configure their level.
package policy

import (
	"encoding/base64"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"piri.dev/piri/pkg/eval"
)

// Level is a rule's configured severity.
type Level string

const (
	Error Level = "error"
	Warn  Level = "warn"
	Off   Level = "off"
)

// Rule is a built-in rule.
type Rule struct {
	ID      string
	Default Level
	Summary string
}

// Rules lists the built-in rules (docs/06 "Built-in rules").
var Rules = []Rule{
	{"PIRI001", Warn, "container image uses :latest or no tag"},
	{"PIRI002", Warn, "container without a memory limit or CPU/memory requests"},
	{"PIRI003", Warn, "privileged container, hostNetwork, hostPID or hostPath volume"},
	{"PIRI004", Warn, "Deployment/StatefulSet container without a readiness probe"},
	{"PIRI005", Error, "Secret data containing a sensitive value that also appears in a ConfigMap"},
	{"PIRI006", Warn, "workload selector labels are not a subset of the pod template labels"},
	{"PIRI007", Error, "object outside the release namespace without spec.multiNamespace"},
}

// Config is the consumer's policy configuration (docs/06 "Configuration
// and custom rules"): rule levels and Starlark policy files. It comes from
// a Release file's spec.policy (FromSpec) or a --policy file (Load), and is
// plain JSON with the Starlark sources embedded, so release revisions can
// store it.
type Config struct {
	// Rules sets levels; rules not listed keep their default. Keys are
	// built-in rule IDs, or IDs the Starlark policies report.
	Rules map[string]Level `json:"rules,omitempty" yaml:"rules,omitempty"`
	// Starlark lists policy files defining check(obj, ctx).
	Starlark []Starlark `json:"starlark,omitempty" yaml:"starlark,omitempty"`
}

// Starlark is a Starlark policy file.
type Starlark struct {
	// File is the path as written, relative to the policy or Release file.
	File string `json:"file" yaml:"file"`
	// Sources are the embedded files (filled when the config is loaded).
	Sources eval.Sources `json:"sources,omitempty" yaml:"sources,omitempty"`
}

// customID is the form of rule IDs Starlark policies report (ORG001).
var customID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,62}$`)

// CheckCustomID validates a rule ID reported by a Starlark policy. The
// PIRI prefix is reserved for built-in rules.
func CheckCustomID(id string) error {
	if strings.HasPrefix(strings.ToUpper(id), "PIRI") {
		return fmt.Errorf("rule ID %q: the PIRI prefix is reserved for built-in rules", id)
	}
	if !customID.MatchString(id) {
		return fmt.Errorf("invalid rule ID %q (want letters, digits, '_', '.' or '-', starting with a letter)", id)
	}
	return nil
}

// Validate checks rule IDs, levels and Starlark files. IDs other than
// built-in ones are allowed only alongside Starlark policies, since only
// those can report them.
func (c *Config) Validate() error {
	ids := make([]string, 0, len(c.Rules))
	for id := range c.Rules {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		l := c.Rules[id]
		if ruleByID(id) == nil {
			if strings.HasPrefix(strings.ToUpper(id), "PIRI") || len(c.Starlark) == 0 {
				return fmt.Errorf("policy: unknown rule %q", id)
			}
			if err := CheckCustomID(id); err != nil {
				return fmt.Errorf("policy: %v", err)
			}
		}
		switch l {
		case Error, Warn, Off:
		default:
			return fmt.Errorf("policy: rule %s: level must be error, warn or off, got %q", id, l)
		}
	}
	for i, s := range c.Starlark {
		if s.File == "" {
			return fmt.Errorf("policy: starlark[%d]: file is required", i)
		}
		if _, ok := s.Sources[path.Base(s.File)]; !ok {
			return fmt.Errorf("policy: starlark[%d]: the source of %s is not embedded", i, s.File)
		}
	}
	return nil
}

func (c *Config) level(id string) Level {
	if c != nil {
		if l, ok := c.Rules[id]; ok {
			return l
		}
	}
	return ruleByID(id).Default
}

// LevelOf returns the configured level of a rule a Starlark policy
// reported at level reported.
func (c *Config) LevelOf(id string, reported Level) Level {
	if c != nil {
		if l, ok := c.Rules[id]; ok {
			return l
		}
	}
	return reported
}

func ruleByID(id string) *Rule {
	for i := range Rules {
		if Rules[i].ID == id {
			return &Rules[i]
		}
	}
	return nil
}

// Object is the view of a rendered object the rules need.
type Object struct {
	Data map[string]any
	// Ref is "group/Kind namespace/name".
	Ref string
	// Index lets callers map violations back to their objects.
	Index int
}

// Input is what Check needs besides the objects.
type Input struct {
	ReleaseNamespace string
	MultiNamespace   bool
	// Sensitive holds the values of fields marked sensitive = True.
	Sensitive []string
	Config    *Config
}

// Violation is one rule finding.
type Violation struct {
	Rule    string
	Level   Level
	Object  int // Object.Index
	Ref     string
	Message string
	// Path is the data path of the part the finding is about
	// ("spec.template.spec.containers[0]"); empty for the whole object.
	Path string
}

func (v Violation) String() string {
	return fmt.Sprintf("%s %s: %s", v.Rule, v.Ref, v.Message)
}

// Check runs every enabled rule. Violations are ordered by object, then rule.
func Check(objs []Object, in Input) []Violation {
	var out []Violation
	add := func(o Object, path, id, format string, args ...any) {
		l := in.Config.level(id)
		if l == Off {
			return
		}
		out = append(out, Violation{Rule: id, Level: l, Object: o.Index, Ref: o.Ref, Message: fmt.Sprintf(format, args...), Path: path})
	}
	secretsWithSensitive := sensitiveInSecrets(objs, in.Sensitive)
	for _, o := range objs {
		kind, _ := o.Data["kind"].(string)
		md, _ := o.Data["metadata"].(map[string]any)
		if ns, _ := md["namespace"].(string); ns != "" && ns != in.ReleaseNamespace && !in.MultiNamespace {
			add(o, "metadata.namespace", "PIRI007", "namespace %q is not the release namespace %q; set spec.multiNamespace: true in piri.yaml if the package needs it", ns, in.ReleaseNamespace)
		}
		if kind == "ConfigMap" && isCore(o) {
			for _, s := range secretsWithSensitive {
				if configMapContains(o.Data, s.value) {
					add(o, "", "PIRI005", "contains a sensitive value that is also stored in %s; keep it only in the Secret", s.secret)
				}
			}
		}
		pod, podPath := podSpec(o.Data)
		if pod == nil {
			continue
		}
		for _, c := range containers(pod) {
			image, _ := c.m["image"].(string)
			if image != "" {
				switch tag := imageTag(image); tag {
				case "":
					add(o, podPath+"."+c.field, "PIRI001", "%s: image %q has no tag; pin a version or digest", c.path, image)
				case "latest":
					add(o, podPath+"."+c.field, "PIRI001", "%s: image %q uses the latest tag; pin a version or digest", c.path, image)
				}
			}
			if missing := missingResources(c.m); len(missing) > 0 {
				add(o, podPath+"."+c.field, "PIRI002", "%s: no %s", c.path, strings.Join(missing, ", "))
			}
			if sc, _ := c.m["securityContext"].(map[string]any); sc["privileged"] == true {
				add(o, podPath+"."+c.field+".securityContext", "PIRI003", "%s: privileged container", c.path)
			}
		}
		for _, f := range []string{"hostNetwork", "hostPID"} {
			if pod[f] == true {
				add(o, podPath+"."+f, "PIRI003", "%s.%s is true", podPath, f)
			}
		}
		vols, _ := pod["volumes"].([]any)
		for i, v := range vols {
			if vm, _ := v.(map[string]any); vm["hostPath"] != nil {
				name, _ := vm["name"].(string)
				add(o, fmt.Sprintf("%s.volumes[%d]", podPath, i), "PIRI003", "%s.volumes[%d] (%s) is a hostPath volume", podPath, i, name)
			}
		}
		if (kind == "Deployment" || kind == "StatefulSet") && group(o) == "apps" {
			for _, c := range containers(pod) {
				if c.init {
					continue
				}
				if c.m["readinessProbe"] == nil {
					add(o, podPath+"."+c.field, "PIRI004", "%s has no readinessProbe", c.path)
				}
			}
		}
		switch kind {
		case "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet":
			if group(o) != "apps" {
				break
			}
			if missing := selectorNotInTemplate(o.Data); len(missing) > 0 {
				add(o, "spec.selector", "PIRI006", "spec.selector.matchLabels %s not in spec.template.metadata.labels", strings.Join(missing, ", "))
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Object != out[j].Object {
			return out[i].Object < out[j].Object
		}
		return out[i].Rule < out[j].Rule
	})
	return out
}

func group(o Object) string {
	av, _ := o.Data["apiVersion"].(string)
	if i := strings.Index(av, "/"); i >= 0 {
		return av[:i]
	}
	return ""
}

func isCore(o Object) bool { return group(o) == "" }

// podSpec returns the pod spec of a workload and its path.
func podSpec(d map[string]any) (map[string]any, string) {
	kind, _ := d["kind"].(string)
	spec, _ := d["spec"].(map[string]any)
	switch kind {
	case "Pod":
		return spec, "spec"
	case "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet", "Job", "ReplicationController":
		t, _ := spec["template"].(map[string]any)
		ps, _ := t["spec"].(map[string]any)
		return ps, "spec.template.spec"
	case "CronJob":
		jt, _ := spec["jobTemplate"].(map[string]any)
		js, _ := jt["spec"].(map[string]any)
		t, _ := js["template"].(map[string]any)
		ps, _ := t["spec"].(map[string]any)
		return ps, "spec.jobTemplate.spec.template.spec"
	}
	return nil, ""
}

type container struct {
	m     map[string]any
	path  string // "containers[0] (name)", for messages
	field string // "containers[0]"
	init  bool
}

func containers(pod map[string]any) []container {
	var out []container
	for _, f := range []string{"initContainers", "containers"} {
		cs, _ := pod[f].([]any)
		for i, c := range cs {
			m, _ := c.(map[string]any)
			if m == nil {
				continue
			}
			name, _ := m["name"].(string)
			field := fmt.Sprintf("%s[%d]", f, i)
			out = append(out, container{m: m, path: field + " (" + name + ")", field: field, init: f == "initContainers"})
		}
	}
	return out
}

// imageTag returns the tag of an image reference, "@" for a digest, or ""
// for no tag.
func imageTag(ref string) string {
	if strings.Contains(ref, "@") {
		return "@"
	}
	slash := strings.LastIndex(ref, "/")
	if colon := strings.LastIndex(ref, ":"); colon > slash {
		return ref[colon+1:]
	}
	return ""
}

func missingResources(c map[string]any) []string {
	res, _ := c["resources"].(map[string]any)
	limits, _ := res["limits"].(map[string]any)
	requests, _ := res["requests"].(map[string]any)
	var missing []string
	if limits["memory"] == nil {
		missing = append(missing, "memory limit")
	}
	if requests["cpu"] == nil {
		missing = append(missing, "CPU request")
	}
	if requests["memory"] == nil && limits["memory"] == nil {
		// A memory limit implies an equal request.
		missing = append(missing, "memory request")
	}
	return missing
}

func selectorNotInTemplate(d map[string]any) []string {
	spec, _ := d["spec"].(map[string]any)
	sel, _ := spec["selector"].(map[string]any)
	ml, _ := sel["matchLabels"].(map[string]any)
	t, _ := spec["template"].(map[string]any)
	tm, _ := t["metadata"].(map[string]any)
	labels, _ := tm["labels"].(map[string]any)
	var missing []string
	for k, v := range ml {
		if labels[k] != v {
			missing = append(missing, fmt.Sprintf("%s=%v", k, v))
		}
	}
	sort.Strings(missing)
	return missing
}

type secretValue struct {
	secret, value string
}

// sensitiveInSecrets finds sensitive values stored in Secrets.
func sensitiveInSecrets(objs []Object, sensitive []string) []secretValue {
	var out []secretValue
	for _, o := range objs {
		if k, _ := o.Data["kind"].(string); k != "Secret" || !isCore(o) {
			continue
		}
		var stored []string
		data, _ := o.Data["data"].(map[string]any)
		for _, v := range data {
			if s, ok := v.(string); ok {
				if b, err := base64.StdEncoding.DecodeString(s); err == nil {
					stored = append(stored, string(b))
				}
			}
		}
		sd, _ := o.Data["stringData"].(map[string]any)
		for _, v := range sd {
			if s, ok := v.(string); ok {
				stored = append(stored, s)
			}
		}
		for _, s := range sensitive {
			if len(s) < 4 {
				continue
			}
			for _, st := range stored {
				if strings.Contains(st, s) {
					out = append(out, secretValue{secret: o.Ref, value: s})
					break
				}
			}
		}
	}
	return out
}

func configMapContains(d map[string]any, val string) bool {
	data, _ := d["data"].(map[string]any)
	for _, v := range data {
		if s, ok := v.(string); ok && strings.Contains(s, val) {
			return true
		}
	}
	bin, _ := d["binaryData"].(map[string]any)
	for _, v := range bin {
		if s, ok := v.(string); ok {
			if b, err := base64.StdEncoding.DecodeString(s); err == nil && strings.Contains(string(b), val) {
				return true
			}
		}
	}
	return false
}
