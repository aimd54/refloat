// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package kubereport reports what a restore of one Kubernetes namespace
// would have and what it would miss. It reads the cluster's API, restores
// nothing and opens no backup, so it never says that a restore works.
package kubereport

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/aimd54/refloat/internal/kube"
	"github.com/aimd54/refloat/internal/secret"
)

// States of a claim.
const (
	StateBackup   = "backup_recorded" // the source records a completed backup
	StateNoBackup = "no_backup"       // the source answered, and records none
	StateUnknown  = "unknown"         // no answer; Reason says why
)

// Report is the result; --json prints it as is. A list that could not be
// read is null, and NotRead says why; an empty list was read and is empty.
type Report struct {
	Namespace string    `json:"namespace"`
	Time      time.Time `json:"time"`
	// RestoreTested is always false: this command restores nothing.
	RestoreTested bool `json:"restore_tested"`
	// ServerVerified is false when nothing proves which server answered.
	ServerVerified     bool     `json:"server_authenticated"`
	ConnectionWarnings []string `json:"connection_warnings"`
	// Complete is false when something could not be read or judged.
	Complete bool      `json:"complete"`
	NotRead  []NotRead `json:"not_read"`

	Claims []Claim `json:"claims"`
	// UnusedClaims are claims that no workload seen here uses. When a
	// workload list was not read, one of those may use them.
	UnusedClaims []Claim        `json:"unused_claims"`
	Targets      []TargetReport `json:"backup_targets"`

	Secrets      []Reference   `json:"secrets"`
	ConfigMaps   []Reference   `json:"config_maps"`
	Literals     []Literal     `json:"secrets_in_manifests"`
	Databases    []Database    `json:"databases"`
	OtherVolumes []OtherVolume `json:"other_volumes"`

	// empty is set when every list was read and the namespace holds nothing.
	empty bool
	// unread is set when none of the namespace's lists could be read.
	unread bool
	// partial is set when some of the workloads could not be read, and
	// noWorkloads when none could.
	partial, noWorkloads bool
}

// NotRead is a resource the report could not read.
type NotRead struct {
	Resource  string `json:"resource"`
	Namespace string `json:"namespace,omitempty"` // empty for cluster-wide resources
	Reason    string `json:"reason"`
	Effect    string `json:"effect"`
}

// Claim is a persistent volume claim and its newest completed backup.
type Claim struct {
	Name   string        `json:"name"`
	UsedBy []string      `json:"used_by"`
	State  string        `json:"state"`
	Reason string        `json:"reason,omitempty"`
	Source string        `json:"source,omitempty"`
	Target string        `json:"target,omitempty"`
	Backup *BackupReport `json:"newest_completed_backup"`
	// NewerNotCompleted is about backups after the newest completed one,
	// or about all of them when none completed; null for none.
	NewerNotCompleted *NotCompleted `json:"newer_not_completed"`
	// Doubts are what the records leave open. A report with one is not
	// complete.
	Doubts []string `json:"doubts"`

	// targets are the backup targets the state depends on.
	targets []string
}

// NotCompleted counts backups that failed or are not finished.
type NotCompleted struct {
	Count       int    `json:"count"`
	NewestState string `json:"newest_state"`
}

// BackupReport is a completed backup. DataTime is null when the source did
// not record it.
type BackupReport struct {
	Name      string     `json:"name"`
	DataTime  *time.Time `json:"data_time"`
	SizeBytes int64      `json:"size_bytes,omitempty"`
}

// TargetReport is a backup target that a claim of the report uses.
type TargetReport struct {
	Name              string     `json:"name"`
	ReportedAvailable bool       `json:"reported_available"`
	LastSync          *time.Time `json:"last_sync"`
	Warning           string     `json:"warning,omitempty"`

	missing bool // the source has no target of this name
}

// Reference is a Secret or ConfigMap that workloads name.
type Reference struct {
	Name string `json:"name"`
	// Keys are those the workloads name. AllKeys is set when one uses the
	// whole object; its other keys are not known, since it is not read.
	Keys    []string `json:"keys"`
	AllKeys bool     `json:"all_keys"`
	UsedBy  []string `json:"used_by"`
}

// Literal says where a manifest holds what looks like a secret. It never
// carries the value.
type Literal struct {
	Workload  string `json:"workload"`
	Container string `json:"container"`
	Where     string `json:"where"`
}

// Database is a workload that runs a database server, by its image name.
type Database struct {
	Workload string   `json:"workload"`
	Engine   string   `json:"engine"`
	Claims   []string `json:"claims"`
	// DumpAge is always "unknown": the report opens no volume.
	DumpAge string `json:"dump_age"`
}

// OtherVolume is a volume of a workload that is not a claim.
type OtherVolume struct {
	Workload string `json:"workload"`
	Volume   string `json:"volume"`
	Type     string `json:"type"`
}

// readError is a resource that could not be read.
type readError struct {
	resource  kube.Resource
	namespace string
	err       error
}

func (e *readError) Error() string { return fmt.Sprintf("%s not read: %s", e.resource, reason(e.err)) }
func (e *readError) Unwrap() error { return e.err }

// reason says in a few words why a read failed.
func reason(err error) string {
	var status *kube.StatusError
	if errors.As(err, &status) {
		switch status.Code {
		case http.StatusUnauthorized:
			return "the API server refused the credentials"
		case http.StatusForbidden:
			return "forbidden to these credentials"
		case http.StatusNotFound:
			return "not found"
		}
	}
	return secret.SanitizeText(err.Error())
}

// effects says what the report lacks when a resource could not be read.
var effects = map[kube.Resource]string{
	claimsResource:       "claims that no workload names are missing here, and no claim's backup could be looked up",
	podsResource:         "workloads that are neither a Deployment nor a StatefulSet are missing here",
	deploymentsResource:  "Deployments without a pod are missing here",
	statefulSetsResource: "StatefulSets without a pod are missing here",
	volumesResource:      "the backups of the claims marked unknown could not be looked up",
	longhornVolumes:      "the backups of the claims marked unknown could not be looked up",
	longhornBackups:      "the backups of the claims marked unknown could not be looked up",
	longhornTargets:      "whether the backup records are up to date is unknown",
}

func (r *Report) notRead(resource kube.Resource, namespace string, err error) {
	entry := NotRead{Resource: resource.String(), Namespace: namespace, Reason: reason(err), Effect: effects[resource]}
	if !slices.Contains(r.NotRead, entry) {
		r.NotRead = append(r.NotRead, entry)
	}
}

// Build reads the namespace and returns its report. What it could not read
// is stated in the report.
func Build(ctx context.Context, client *kube.Client, namespace string, sources []Source, now time.Time) Report {
	r := Report{
		Namespace: namespace, Time: now.UTC(), NotRead: []NotRead{},
		ServerVerified: client.Verified(), ConnectionWarnings: nonNil(client.Warnings()),
	}

	claims, claimsErr := kube.List[claimObject](ctx, client, claimsResource, namespace, "")
	pods, podsErr := kube.List[podObject](ctx, client, podsResource, namespace, "")
	deployments, deploymentsErr := kube.List[controllerObject](ctx, client, deploymentsResource, namespace, "")
	statefulSets, statefulSetsErr := kube.List[controllerObject](ctx, client, statefulSetsResource, namespace, "")
	failed := 0
	for _, read := range []struct {
		resource kube.Resource
		err      error
	}{
		{claimsResource, claimsErr}, {podsResource, podsErr},
		{deploymentsResource, deploymentsErr}, {statefulSetsResource, statefulSetsErr},
	} {
		if read.err != nil {
			failed++
			r.notRead(read.resource, namespace, read.err)
		}
	}
	r.unread = failed == 4
	r.partial = podsErr != nil || deploymentsErr != nil || statefulSetsErr != nil
	r.noWorkloads = podsErr != nil && deploymentsErr != nil && statefulSetsErr != nil
	r.empty = failed == 0 && len(claims)+len(pods)+len(deployments)+len(statefulSets) == 0

	n := newNeeds()
	for _, d := range deployments {
		n.addPod("Deployment/"+d.Metadata.Name, "", d.Spec.Template.Spec)
	}
	for _, s := range statefulSets {
		workload := "StatefulSet/" + s.Metadata.Name
		n.addPod(workload, "", s.Spec.Template.Spec)
		if !n.addStatefulSet(s, claims) {
			r.NotRead = append(r.NotRead, NotRead{
				Resource: statefulSetsResource.String(), Namespace: namespace,
				Reason: fmt.Sprintf("%s asks for %d replicas, over the %d that are checked", workload, s.replicas(), maxReplicas),
				Effect: "claims it needs may be missing here",
			})
		}
	}
	for _, p := range pods {
		n.addPod(workloadOf(p), p.Metadata.Name, p.Spec)
	}

	r.fillNeeds(n)
	r.fillClaims(ctx, client, sources, n, claims, claimsErr)
	r.fillTargets(ctx, sources, now)

	r.Complete = len(r.NotRead) == 0 && !r.empty &&
		!slices.ContainsFunc(slices.Concat(r.Claims, r.UnusedClaims), func(c Claim) bool {
			return c.State == StateUnknown || len(c.Doubts) > 0
		}) &&
		!slices.ContainsFunc(r.Targets, func(t TargetReport) bool { return t.missing })
	return r
}

// fillNeeds copies what the workloads name. The lists stay null when no
// workload could be read.
func (r *Report) fillNeeds(n *needs) {
	if r.noWorkloads {
		return
	}
	r.Secrets, r.ConfigMaps = references(n.secrets), references(n.configMaps)
	r.Literals = slices.SortedFunc(maps.Keys(n.literals), func(a, b Literal) int {
		return cmp.Or(cmp.Compare(a.Workload, b.Workload), cmp.Compare(a.Container, b.Container),
			cmp.Compare(a.Where, b.Where))
	})
	r.OtherVolumes = slices.SortedFunc(maps.Keys(n.others), func(a, b OtherVolume) int {
		return cmp.Or(cmp.Compare(a.Workload, b.Workload), cmp.Compare(a.Volume, b.Volume), cmp.Compare(a.Type, b.Type))
	})
	r.Databases = []Database{}
	for _, workload := range slices.Sorted(maps.Keys(n.databases)) {
		db := *n.databases[workload]
		db.DumpAge = "unknown"
		db.Claims = []string{}
		for _, claim := range slices.Sorted(maps.Keys(n.claims)) {
			if n.claims[claim][workload] {
				db.Claims = append(db.Claims, claim)
			}
		}
		r.Databases = append(r.Databases, db)
	}
	r.Literals = nonNil(r.Literals)
	r.OtherVolumes = nonNil(r.OtherVolumes)
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func references(refs map[string]*needed) []Reference {
	out := []Reference{}
	for _, name := range slices.Sorted(maps.Keys(refs)) {
		ref := refs[name]
		out = append(out, Reference{Name: name, Keys: nonNil(ref.keys.sorted()), AllKeys: ref.whole, UsedBy: ref.workloads.sorted()})
	}
	return out
}

// fillClaims looks up the backups of every claim: those the workloads name
// and those of the namespace that none uses.
func (r *Report) fillClaims(ctx context.Context, client *kube.Client, sources []Source, n *needs, claims []claimObject, claimsErr error) {
	known := map[string]claimObject{}
	for _, c := range claims {
		known[c.Metadata.Name] = c
	}
	if !r.noWorkloads && (claimsErr == nil || len(n.claims) > 0) {
		r.Claims = []Claim{}
	}
	for _, name := range slices.Sorted(maps.Keys(n.claims)) {
		claim := Claim{Name: name, UsedBy: n.claims[name].sorted(), State: StateUnknown, Doubts: []string{}}
		object, found := known[name]
		switch {
		case claimsErr != nil:
			claim.Reason = "the claim could not be read"
		case !found:
			claim.Reason = "the namespace has no claim of this name"
		default:
			r.lookUp(ctx, client, sources, object, &claim)
		}
		r.Claims = append(r.Claims, claim)
	}
	if claimsErr != nil {
		return
	}
	r.UnusedClaims = []Claim{}
	for _, name := range slices.Sorted(maps.Keys(known)) {
		if n.claims[name] == nil {
			claim := Claim{Name: name, UsedBy: []string{}, State: StateUnknown, Doubts: []string{}}
			r.lookUp(ctx, client, sources, known[name], &claim)
			r.UnusedClaims = append(r.UnusedClaims, claim)
		}
	}
}

// lookUp follows a claim to its volume and its backups. The claim stays
// unknown unless a source answered.
func (r *Report) lookUp(ctx context.Context, client *kube.Client, sources []Source, object claimObject, claim *Claim) {
	if object.Spec.VolumeName == "" {
		claim.Reason = "the claim is bound to no volume"
		return
	}
	pv, err := kube.Get[PersistentVolume](ctx, client, volumesResource, "", object.Spec.VolumeName)
	if err != nil {
		claim.Reason = "its persistent volume could not be read: " + reason(err)
		r.notRead(volumesResource, "", err)
		return
	}
	ref := pv.Spec.ClaimRef
	if ref == nil || ref.Namespace != r.Namespace || ref.Name != object.Metadata.Name ||
		(ref.UID != "" && ref.UID != object.Metadata.UID) {
		claim.Reason = "the persistent volume it names is not bound to this claim"
		return
	}
	i := slices.IndexFunc(sources, func(s Source) bool { return s.Handles(pv) })
	if i < 0 {
		claim.Reason = "no backup source supported here covers this type of volume"
		if pv.Spec.CSI != nil {
			claim.Reason += " (" + pv.Spec.CSI.Driver + ")"
		}
		return
	}
	claim.Source = sources[i].Name()
	found, err := sources[i].Backups(ctx, pv)
	if err != nil {
		claim.Reason = reason(err)
		var read *readError
		if errors.As(err, &read) {
			claim.Reason = read.Error()
			r.notRead(read.resource, read.namespace, read.err)
		}
		return
	}
	claim.judge(found, r.Time)
}

// judge fills the claim from what its source records.
func (c *Claim) judge(found VolumeBackups, now time.Time) {
	c.Doubts = append(c.Doubts, found.Doubts...)
	newest := newestCompleted(found.Backups)
	c.NewerNotCompleted = newerNotCompleted(found.Backups, newest)
	c.Target = found.Target
	if newest == nil {
		c.State = StateNoBackup
		if c.NewerNotCompleted != nil {
			c.Reason = fmt.Sprintf("%d recorded, none completed", c.NewerNotCompleted.Count)
		}
	} else {
		c.State = StateBackup
		c.Target = newest.Target
		c.Backup = &BackupReport{Name: newest.Name, SizeBytes: newest.SizeBytes, DataTime: timeOrNil(newest.DataTime)}
		if newest.Error != "" {
			c.Doubts = append(c.Doubts, c.Source+" records an error for this backup too: "+clip(secret.SanitizeText(newest.Error)))
		}
		if newest.DataTime.After(now.Add(maxClockSkew)) {
			c.Doubts = append(c.Doubts, "the data time is in the future: the clocks disagree")
		}
		undated := 0
		for _, b := range found.Backups {
			if b.Completed && b.DataTime.IsZero() {
				undated++
			}
		}
		switch {
		case undated == 1:
			c.Doubts = append(c.Doubts, "1 completed backup has no data time, so which is the newest is not known")
		case undated > 1:
			c.Doubts = append(c.Doubts, fmt.Sprintf("%d completed backups have no data time, so which is the newest is not known", undated))
		}
	}
	if c.Target == "" {
		c.Doubts = append(c.Doubts, "its backup target is not known, so this may be out of date")
	}
	for _, target := range []string{c.Target, found.Target} {
		if target != "" && !slices.Contains(c.targets, target) {
			c.targets = append(c.targets, target)
		}
	}
}

// clip bounds a text that comes from the cluster.
func clip(text string) string {
	if runes := []rune(text); len(runes) > 200 {
		return string(runes[:200]) + "..."
	}
	return text
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

// fillTargets judges the targets that the claims' backups depend on.
func (r *Report) fillTargets(ctx context.Context, sources []Source, now time.Time) {
	r.Targets = []TargetReport{}
	for _, source := range sources {
		wanted := set{}
		used := false
		for _, claim := range slices.Concat(r.Claims, r.UnusedClaims) {
			if claim.Source == source.Name() {
				used = true
				for _, target := range claim.targets {
					wanted[target] = true
				}
			}
		}
		if !used {
			continue
		}
		targets, err := source.Targets(ctx)
		if err != nil {
			r.Targets = nil
			var read *readError
			if errors.As(err, &read) {
				r.notRead(read.resource, read.namespace, read.err)
			} else {
				r.NotRead = append(r.NotRead, NotRead{Resource: source.Name() + " backup targets", Reason: reason(err), Effect: effects[longhornTargets]})
			}
			return
		}
		for _, name := range wanted.sorted() {
			i := slices.IndexFunc(targets, func(t Target) bool { return t.Name == name })
			if i < 0 {
				r.Targets = append(r.Targets, TargetReport{Name: name, Warning: "this target no longer exists", missing: true})
				continue
			}
			t := targets[i]
			r.Targets = append(r.Targets, TargetReport{
				Name: name, ReportedAvailable: t.Available, LastSync: timeOrNil(t.LastSync), Warning: t.warning(now),
			})
		}
	}
}

// minSyncAge is the age under which a sync always counts as recent.
const minSyncAge = 15 * time.Minute

// maxClockSkew is how far in the future a time can be without a warning.
const maxClockSkew = 5 * time.Minute

// warning says why the target's records may be out of date, "" when it
// synced within three poll intervals.
func (t Target) warning(now time.Time) string {
	age := now.Sub(t.LastSync)
	switch {
	case t.LastSync.IsZero():
		return "it has never synced"
	case age < -maxClockSkew:
		return "its last sync is in the future: the clocks disagree"
	case t.PollInterval <= 0:
		return fmt.Sprintf("it does not sync on a schedule, and last did %s ago", ageString(age))
	case age > max(3*t.PollInterval, minSyncAge):
		return fmt.Sprintf("it last synced %s ago, and should every %s", ageString(age), ageString(t.PollInterval))
	case !t.Available:
		return "it reports itself unavailable"
	}
	return ""
}
