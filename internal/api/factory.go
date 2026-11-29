package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Defaults for optional factory fields.
const (
	DefaultMaxOpenAgentPullRequests = 3
	DefaultPollInterval             = "1m"
	// DefaultAcceptancePath is the root of the acceptance checks.
	DefaultAcceptancePath = "acceptance"
	// DefaultClaimExpiry is how long a ticket claim lives (record 0003).
	DefaultClaimExpiry = "2h"
	// MinClaimMargin is added to the longest task deadline. The claim expiry
	// must be more than the sum, so verify and publish fit inside a claim.
	MinClaimMargin = 30 * time.Minute
	// MaxTrustedLogins is the most logins the list may hold.
	MaxTrustedLogins = 20
	// FactoryDir is the directory in the repository that holds the factory's
	// own files. It is always protected.
	FactoryDir = ".factory"
)

// DefaultProtectedPaths is the default of spec.protectedPaths.
func DefaultProtectedPaths() []string { return []string{".github/**"} }

// Factory is the file that names the repository and the review cap.
type Factory struct {
	APIVersion string      `json:"apiVersion" yaml:"apiVersion"`
	Kind       string      `json:"kind" yaml:"kind"`
	Metadata   ObjectMeta  `json:"metadata" yaml:"metadata"`
	Spec       FactorySpec `json:"spec" yaml:"spec"`
}

// FactorySpec is the body of a Factory.
type FactorySpec struct {
	// Repository is the git host repository as owner/name.
	Repository    string `json:"repository" yaml:"repository"`
	DefaultWorker Worker `json:"defaultWorker" yaml:"defaultWorker"`
	// MaxOpenAgentPullRequests is the review capacity brake.
	MaxOpenAgentPullRequests int `json:"maxOpenAgentPullRequests,omitempty" yaml:"maxOpenAgentPullRequests,omitempty"`
	// PollInterval is a duration string such as 1m.
	PollInterval string `json:"pollInterval,omitempty" yaml:"pollInterval,omitempty"`
	// AcceptancePath is the root of the acceptance checks, relative to the
	// repository. Checks live under <AcceptancePath>/<goal number>/.
	AcceptancePath string `json:"acceptancePath,omitempty" yaml:"acceptancePath,omitempty"`
	// Start is the optional command that lets Try it start the application.
	Start string `json:"start,omitempty" yaml:"start,omitempty"`
	// TrustedLogins lists the people whose words count (record 0003). It is
	// required: a missing or empty list stops the load.
	TrustedLogins []TrustedLogin `json:"trustedLogins" yaml:"trustedLogins"`
	// ClaimExpiry is a duration string. It defaults to 2h.
	ClaimExpiry string `json:"claimExpiry,omitempty" yaml:"claimExpiry,omitempty"`
	// LockTickets is nil only before defaults are applied. An absent field
	// reads as true. An explicit false is kept.
	LockTickets *bool `json:"lockTickets,omitempty" yaml:"lockTickets,omitempty"`
	// ProtectedPaths adds to the fixed protected paths. Nil means the
	// default. An empty list removes the default.
	ProtectedPaths []string  `json:"protectedPaths,omitempty" yaml:"protectedPaths,omitempty"`
	RiskPaths      RiskPaths `json:"riskPaths,omitempty" yaml:"riskPaths,omitempty"`
}

// TrustedLogin is one account on the trusted list. The id is the account's
// numeric id on the git host. A login alone is never trusted, because a
// login can be renamed and reused.
type TrustedLogin struct {
	Login string `json:"login" yaml:"login"`
	ID    int64  `json:"id" yaml:"id"`
}

// RiskPaths lists the path patterns that raise the risk of a change, by kind.
type RiskPaths struct {
	Contract     []string `json:"contract,omitempty" yaml:"contract,omitempty"`
	Security     []string `json:"security,omitempty" yaml:"security,omitempty"`
	Dependencies []string `json:"dependencies,omitempty" yaml:"dependencies,omitempty"`
	// Documents lists paths whose change alone is low risk.
	Documents []string `json:"documents,omitempty" yaml:"documents,omitempty"`
}

// FixedProtectedPaths returns the paths that are always protected: the
// factory directory and the acceptance path. Each task has its own exception
// (onboard for the factory directory, acceptance for the acceptance path).
func (f *Factory) FixedProtectedPaths() []string {
	ap := f.Spec.AcceptancePath
	if ap == "" {
		ap = DefaultAcceptancePath
	}
	return []string{FactoryDir + "/**", ap + "/**"}
}

// ParseFactory reads a factory file, applies defaults and validates it.
// Unknown fields are an error.
func ParseFactory(data []byte) (*Factory, error) {
	var f Factory
	if err := decodeYAMLStrict(data, &f); err != nil {
		return nil, err
	}
	// The decoder turns 1.5 and 0x10 into whole numbers and "no" into false.
	// The fields below decide who is trusted, so the text must be exact.
	if err := checkFactoryScalars(data); err != nil {
		return nil, err
	}
	f.ApplyDefaults()
	if err := f.Validate(); err != nil {
		return nil, err
	}
	return &f, nil
}

// ApplyDefaults fills defaults for unset optional fields.
func (f *Factory) ApplyDefaults() {
	if f.Spec.MaxOpenAgentPullRequests == 0 {
		f.Spec.MaxOpenAgentPullRequests = DefaultMaxOpenAgentPullRequests
	}
	if f.Spec.PollInterval == "" {
		f.Spec.PollInterval = DefaultPollInterval
	}
	if f.Spec.AcceptancePath == "" {
		f.Spec.AcceptancePath = DefaultAcceptancePath
	}
	if f.Spec.ProtectedPaths == nil {
		f.Spec.ProtectedPaths = DefaultProtectedPaths()
	}
	if f.Spec.ClaimExpiry == "" {
		f.Spec.ClaimExpiry = DefaultClaimExpiry
	}
	if f.Spec.LockTickets == nil {
		t := true
		f.Spec.LockTickets = &t
	}
}

// loginPattern is 1 to 39 ASCII letters, digits and "-". The two rules on
// dashes are checked apart.
var loginPattern = regexp.MustCompile(`\A[A-Za-z0-9-]{1,39}\z`)

// asciiLower lowers only A to Z, never with Unicode case folding.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

func (f *Factory) checkTrusted(p *problems) {
	list := f.Spec.TrustedLogins
	if len(list) < 1 || len(list) > MaxTrustedLogins {
		p.add("spec.trustedLogins", "must hold 1 to %d logins", MaxTrustedLogins)
	}
	logins, ids := map[string]bool{}, map[int64]bool{}
	for i, l := range list {
		field := fmt.Sprintf("spec.trustedLogins[%d]", i)
		low := asciiLower(l.Login)
		switch {
		case !loginPattern.MatchString(l.Login) || strings.HasPrefix(l.Login, "-") || strings.HasSuffix(l.Login, "-") || strings.Contains(l.Login, "--"):
			p.add(field+".login", "must be 1 to 39 ASCII letters, digits and -, with no - at either end and no --")
		case low == "ghost":
			p.add(field+".login", "must not be a placeholder account")
		case logins[low]:
			p.add(field+".login", "duplicate login (logins are compared in ASCII lower case)")
		}
		logins[low] = true
		switch {
		case l.ID <= 0:
			p.add(field+".id", "must be above 0")
		case ids[l.ID]:
			p.add(field+".id", "duplicate id")
		}
		ids[l.ID] = true
	}
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)

// Validate checks the factory. Call ApplyDefaults first.
func (f *Factory) Validate() error {
	var p problems
	checkHeader(&p, f.APIVersion, f.Kind, KindFactory, f.Metadata.Name)
	if !repoName.MatchString(f.Spec.Repository) {
		p.add("spec.repository", "must be owner/name")
	}
	checkWorker(&p, "spec.defaultWorker", f.Spec.DefaultWorker)
	if f.Spec.MaxOpenAgentPullRequests < 1 {
		p.add("spec.maxOpenAgentPullRequests", "must be 1 or more")
	}
	if err := parsePositiveDuration(f.Spec.PollInterval); err != nil {
		p.add("spec.pollInterval", "must be a positive duration such as 1m: %v", err)
	}
	ap := f.Spec.AcceptancePath
	if !cleanRelativePath(ap) || strings.ContainsAny(ap, "*?[{ ") {
		p.add("spec.acceptancePath", "must be a plain relative directory below the repository root: no leading /, no trailing /, no empty, . or .. part, no glob character (* ? [ {) and no space")
	}
	f.checkTrusted(&p)
	if d, err := time.ParseDuration(f.Spec.ClaimExpiry); err != nil || d <= 0 {
		p.add("spec.claimExpiry", "must be a positive duration such as 2h")
	}
	if f.Spec.LockTickets == nil {
		p.add("spec.lockTickets", "must be set (call ApplyDefaults first)")
	}
	f.checkPaths(&p)
	return p.err()
}

// riskEntry is one risk pattern with the name of the field it came from.
type riskEntry struct{ pattern, field string }

// riskEntries lists every risk pattern, in a fixed order.
func (f *Factory) riskEntries() []riskEntry {
	var out []riskEntry
	for _, l := range []struct {
		name string
		list []string
	}{
		{"contract", f.Spec.RiskPaths.Contract},
		{"security", f.Spec.RiskPaths.Security},
		{"dependencies", f.Spec.RiskPaths.Dependencies},
		{"documents", f.Spec.RiskPaths.Documents},
	} {
		for i, g := range l.list {
			out = append(out, riskEntry{g, fmt.Sprintf("spec.riskPaths.%s[%d]", l.name, i)})
		}
	}
	return out
}

// checkPaths validates the path patterns and rejects a protected pattern and
// a risk pattern that overlap.
func (f *Factory) checkPaths(p *problems) {
	var protected []riskEntry
	for _, g := range f.FixedProtectedPaths() {
		protected = append(protected, riskEntry{g, "the fixed protected paths"})
	}
	for i, g := range f.Spec.ProtectedPaths {
		field := fmt.Sprintf("spec.protectedPaths[%d]", i)
		checkGlob(p, field, g)
		protected = append(protected, riskEntry{g, field})
	}
	for _, r := range f.riskEntries() {
		checkGlob(p, r.field, r.pattern)
		for _, pr := range protected {
			if patternsOverlap(r.pattern, pr.pattern) {
				p.add(r.field, "%q overlaps %q in %s: a path cannot be both protected and a risk path", r.pattern, pr.pattern, pr.field)
				break
			}
		}
	}
}

// CheckTaskProtectedPaths checks a task's protectedPaths against the risk
// paths of the factory file with the same overlap rule as the factory file
// uses. The task and the factory are in different files, so the caller must
// run this when it has loaded both.
func CheckTaskProtectedPaths(t *Task, f *Factory) error {
	var p problems
	risks := f.riskEntries()
	for i, g := range t.Spec.ProtectedPaths {
		for _, r := range risks {
			if patternsOverlap(g, r.pattern) {
				p.add(fmt.Sprintf("spec.protectedPaths[%d]", i),
					"%q overlaps %q in %s of the factory file: a path cannot be both protected and a risk path", g, r.pattern, r.field)
				break
			}
		}
	}
	return p.err()
}

// literalPrefix is the part of a pattern before its first glob character.
func literalPrefix(pat string) string {
	if i := strings.IndexAny(pat, "*?["); i >= 0 {
		return pat[:i]
	}
	return pat
}

// patternsOverlap reports whether two path patterns can match the same path.
// It is a prefix rule, not a full glob intersection: two patterns overlap when
// the literal prefix of one (the part before its first glob character, without
// a trailing slash) is a path prefix of the literal prefix of the other, on a
// whole-segment boundary. Limits: a pattern that starts with a glob character,
// such as **/*_test.go or *.md, has no literal prefix and is compared with
// other patterns by exact string only. A prefix that ends inside a segment
// (go.* against go.mod) is not seen as overlapping. So the rule catches the
// usual mistakes and is not a proof that two lists are disjoint.
func patternsOverlap(a, b string) bool {
	if a == b {
		return true
	}
	pa := strings.TrimRight(literalPrefix(a), "/")
	pb := strings.TrimRight(literalPrefix(b), "/")
	if pa == "" || pb == "" {
		return false
	}
	return pa == pb || strings.HasPrefix(pb, pa+"/") || strings.HasPrefix(pa, pb+"/")
}

// factorySpecWire is FactorySpec as written. ProtectedPaths is a pointer so
// that an explicit empty list is kept and only a nil list is left out. Without
// this, omitempty would drop an empty list and a re-parse would bring back the
// default.
type factorySpecWire struct {
	Repository               string         `json:"repository" yaml:"repository"`
	DefaultWorker            Worker         `json:"defaultWorker" yaml:"defaultWorker"`
	MaxOpenAgentPullRequests int            `json:"maxOpenAgentPullRequests,omitempty" yaml:"maxOpenAgentPullRequests,omitempty"`
	PollInterval             string         `json:"pollInterval,omitempty" yaml:"pollInterval,omitempty"`
	AcceptancePath           string         `json:"acceptancePath,omitempty" yaml:"acceptancePath,omitempty"`
	TrustedLogins            []TrustedLogin `json:"trustedLogins" yaml:"trustedLogins"`
	ClaimExpiry              string         `json:"claimExpiry,omitempty" yaml:"claimExpiry,omitempty"`
	LockTickets              *bool          `json:"lockTickets,omitempty" yaml:"lockTickets,omitempty"`
	Start                    string         `json:"start,omitempty" yaml:"start,omitempty"`
	ProtectedPaths           *[]string      `json:"protectedPaths,omitempty" yaml:"protectedPaths,omitempty"`
	RiskPaths                RiskPaths      `json:"riskPaths,omitempty" yaml:"riskPaths,omitempty"`
}

func (s FactorySpec) wire() factorySpecWire {
	w := factorySpecWire{
		Repository: s.Repository, DefaultWorker: s.DefaultWorker,
		MaxOpenAgentPullRequests: s.MaxOpenAgentPullRequests, PollInterval: s.PollInterval,
		AcceptancePath: s.AcceptancePath, Start: s.Start, RiskPaths: s.RiskPaths,
		TrustedLogins: s.TrustedLogins, ClaimExpiry: s.ClaimExpiry, LockTickets: s.LockTickets,
	}
	if s.ProtectedPaths != nil {
		w.ProtectedPaths = &s.ProtectedPaths
	}
	return w
}

// MarshalJSON keeps an explicit empty protectedPaths list.
func (s FactorySpec) MarshalJSON() ([]byte, error) { return json.Marshal(s.wire()) }

// MarshalYAML keeps an explicit empty protectedPaths list.
func (s FactorySpec) MarshalYAML() (any, error) { return s.wire(), nil }

// ValidateFactoryAndTasks validates a factory file together with the task
// files of the same repository. It runs the factory's own checks, each task's
// own checks, and the check of every task's protectedPaths against the risk
// paths of the factory (CheckTaskProtectedPaths). It also rejects two tasks
// with one name. Every error from a task starts with tasks.<task name>. The
// factory and the tasks must have their defaults applied. The orchestrator
// calls this when it loads .factory/.
func ValidateFactoryAndTasks(f *Factory, tasks []*Task) error {
	var p problems
	var fve ValidationErrors
	if errors.As(f.Validate(), &fve) {
		p.list = append(p.list, fve...)
	}
	longest := time.Duration(0)
	seen := map[string]bool{}
	for i, t := range tasks {
		if t == nil {
			p.add(fmt.Sprintf("tasks[%d]", i), "must not be nil")
			continue
		}
		prefix := "tasks." + t.Metadata.Name
		if seen[t.Metadata.Name] {
			p.add(prefix+".metadata.name", "duplicate task name %q", t.Metadata.Name)
		}
		seen[t.Metadata.Name] = true
		p.addNested(prefix, t.Validate())
		p.addNested(prefix, CheckTaskProtectedPaths(t, f))
		if d, err := time.ParseDuration(t.Spec.Limits.Deadline); err == nil && d > longest {
			longest = d
		}
	}
	if exp, err := time.ParseDuration(f.Spec.ClaimExpiry); err == nil && exp > 0 && exp <= longest+MinClaimMargin {
		p.add("spec.claimExpiry", "must be more than the longest task deadline (%s) plus %s", longest, MinClaimMargin)
	}
	return p.err()
}

// plainInt is the one way an id may be written: decimal, no sign other than a
// minus, no leading zero, no underscore, no point, no exponent.
var plainInt = regexp.MustCompile(`\A(?:0|-?[1-9][0-9]*)\z`)

// UnmarshalJSON reads a trusted login. The id must be a plain JSON integer:
// not 1.0, not 1e3, not a string and not null. The login must be a string.
func (l *TrustedLogin) UnmarshalJSON(data []byte) error {
	var raw struct {
		Login json.RawMessage `json:"login"`
		ID    json.RawMessage `json:"id"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return fmt.Errorf("trusted login: %w", err)
	}
	var out TrustedLogin
	if raw.Login != nil {
		if err := json.Unmarshal(raw.Login, &out.Login); err != nil || string(bytes.TrimSpace(raw.Login)) == "null" {
			return errors.New("trusted login: login must be a string")
		}
	}
	if raw.ID != nil {
		text := string(bytes.TrimSpace(raw.ID))
		id, err := strconv.ParseInt(text, 10, 64)
		if !plainInt.MatchString(text) || err != nil {
			return errors.New("trusted login: id must be a plain whole number")
		}
		out.ID = id
	}
	*l = out
	return nil
}

// checkFactoryScalars reads the text of the fields whose meaning must not
// change in the decoder: trustedLogins (login and id), lockTickets and
// claimExpiry. An absent field is fine. A field that is present must be
// written the one plain way.
func checkFactoryScalars(data []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("parse yaml: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil
	}
	var p problems
	if hasAlias(&doc) {
		p.add("spec", "anchors, aliases and merge keys are not allowed")
		return p.err()
	}
	spec := mapValue(doc.Content[0], "spec")
	if spec == nil {
		return nil
	}
	if n := mapValue(spec, "lockTickets"); n != nil {
		if n.Kind != yaml.ScalarNode || n.Tag != "!!bool" || (n.Value != "true" && n.Value != "false") {
			p.add("spec.lockTickets", "must be true or false")
		}
	}
	if n := mapValue(spec, "claimExpiry"); n != nil {
		if n.Kind != yaml.ScalarNode || n.Tag != "!!str" || n.Value == "" {
			p.add("spec.claimExpiry", "must be a duration written as text, such as 2h")
		}
	}
	if list := mapValue(spec, "trustedLogins"); list != nil && list.Kind == yaml.SequenceNode {
		for i, item := range list.Content {
			field := fmt.Sprintf("spec.trustedLogins[%d]", i)
			if n := mapValue(item, "id"); n != nil {
				if n.Kind != yaml.ScalarNode || n.Tag != "!!int" || !plainInt.MatchString(n.Value) {
					p.add(field+".id", "must be written as a plain decimal whole number")
				}
			}
			if n := mapValue(item, "login"); n != nil {
				// The text is kept as written, so 0123 and 1e3 are legal
				// logins. A null is not a login.
				if n.Kind != yaml.ScalarNode || n.Tag == "!!null" || n.Value == "" {
					p.add(field+".login", "must be written as text")
				}
			}
		}
	}
	return p.err()
}

// mapValue returns the value of a key in a mapping node, or nil. An alias is
// followed no further: it reads as a value that is not plain.
func mapValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// hasAlias reports whether the tree holds an alias, an anchor or a merge key.
// They would let a value be written in one place and read in another.
func hasAlias(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode || n.Anchor != "" || n.Tag == "!!merge" {
		return true
	}
	for _, c := range n.Content {
		if hasAlias(c) {
			return true
		}
	}
	return false
}
