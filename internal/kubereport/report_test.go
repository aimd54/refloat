// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package kubereport

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/kube"
)

var testNow = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

func build(t *testing.T, f *fakeAPI) Report {
	t.Helper()
	cfg, err := kube.Load(f.kubeconfig(t), "", func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	client, err := kube.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return Build(t.Context(), client, "photos", []Source{longhorn{client: client, namespace: "longhorn-system"}}, testNow)
}

func claimNamed(t *testing.T, r Report, name string) Claim {
	t.Helper()
	i := slices.IndexFunc(r.Claims, func(c Claim) bool { return c.Name == name })
	if i < 0 {
		t.Fatalf("no claim %s in %+v", name, r.Claims)
	}
	return r.Claims[i]
}

func mustContain(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
}

// allowed is what ADR-0007 lists, and all of it.
var allowed = func() map[permission]bool {
	out := map[permission]bool{}
	for _, verb := range []string{"get", "list"} {
		for _, p := range []permission{
			{"", "", "persistentvolumeclaims", "photos"},
			{"", "", "pods", "photos"},
			{"", "apps", "deployments", "photos"},
			{"", "apps", "statefulsets", "photos"},
			{"", "", "persistentvolumes", ""},
			{"", "longhorn.io", "backups", "longhorn-system"},
			{"", "longhorn.io", "backuptargets", "longhorn-system"},
			{"", "longhorn.io", "volumes", "longhorn-system"},
		} {
			p.verb = verb
			out[p] = true
		}
	}
	return out
}()

func TestExampleRoleGrantsExactlyTheListedRights(t *testing.T) {
	if got := rightsOf(t, readYAML(t, rbacFile)); !maps.Equal(got, allowed) {
		t.Errorf("rights of the example = %v\nwant %v", got, allowed)
	}
}

func TestReportUsesOnlyTheListedRights(t *testing.T) {
	f := newFakeAPI(t)
	r := build(t, f)
	if !r.Complete {
		t.Errorf("incomplete under the example role: %+v", r.NotRead)
	}
	plurals := set{}
	for p := range f.seen {
		if !allowed[p] {
			t.Errorf("request outside the listed rights: %+v", p)
		}
		plurals[p.plural] = true
	}
	if len(plurals) != 8 {
		t.Errorf("resources read = %v; want all 8", plurals.sorted())
	}
}

func TestClaims(t *testing.T) {
	r := build(t, newFakeAPI(t))

	// backup-a1 finished uploading later than backup-a2 and holds older
	// data; backup-a3 holds newer data and is not complete.
	library := claimNamed(t, r, "library")
	if library.State != StateBackup || library.Backup.Name != "backup-a2" || library.Target != "default" ||
		library.Backup.SizeBytes != 524288000 || !library.Backup.DataTime.Equal(time.Date(2026, 12, 30, 19, 0, 4, 0, time.UTC)) {
		t.Errorf("library = %+v, backup %+v", library, library.Backup)
	}
	if !slices.Equal(library.UsedBy, []string{"Deployment/web"}) {
		t.Errorf("library used by %v", library.UsedBy)
	}
	if c := claimNamed(t, r, "thumbs"); c.State != StateNoBackup || c.Backup != nil || c.Reason != "1 recorded, none completed" {
		t.Errorf("thumbs = %+v", c)
	}
	// The StatefulSet has no pod: its claim comes from the template.
	if c := claimNamed(t, r, "data-db-0"); c.State != StateBackup || !slices.Equal(c.UsedBy, []string{"StatefulSet/db"}) {
		t.Errorf("data-db-0 = %+v", c)
	}
	// Only the operator's pod names this claim.
	if c := claimNamed(t, r, "people-1"); c.State != StateBackup || !slices.Equal(c.UsedBy, []string{"Cluster/people"}) {
		t.Errorf("people-1 = %+v", c)
	}
	if len(r.Claims) != 4 || len(r.UnusedClaims) != 1 || r.UnusedClaims[0].Name != "old-exports" || r.UnusedClaims[0].State != StateNoBackup {
		t.Errorf("claims = %+v\nunused = %+v", r.Claims, r.UnusedClaims)
	}
}

func TestNeeds(t *testing.T) {
	r := build(t, newFakeAPI(t))
	web := []string{"Deployment/web"}
	wantSecrets := []Reference{
		{"db-login", []string{"password", "username"}, false, web},
		{"migration", []string{"role"}, false, web},
		{"registry-login", []string{}, true, web},
		{"sidecar", []string{}, true, web},
		{"signing", []string{"private.pem"}, false, web},
		{"web-env", []string{}, true, web},
		{"web-tls", []string{"tls.key"}, false, web},
	}
	if !reflect.DeepEqual(r.Secrets, wantSecrets) {
		t.Errorf("secrets = %+v", r.Secrets)
	}
	wantMaps := []Reference{
		{"flags", []string{}, true, web},
		{"web-config", []string{}, true, web},
		{"web-files", []string{}, true, web},
		{"web-theme", []string{"name"}, false, web},
	}
	if !reflect.DeepEqual(r.ConfigMaps, wantMaps) {
		t.Errorf("config maps = %+v", r.ConfigMaps)
	}
	wantLiterals := []Literal{
		{"Deployment/web", "web", "command"},
		{"Deployment/web", "web", "variable CACHE_URL"},
		{"Deployment/web", "web", "variable SMTP_PASSWORD"},
	}
	if !reflect.DeepEqual(r.Literals, wantLiterals) {
		t.Errorf("literals = %+v", r.Literals)
	}
	wantDatabases := []Database{
		{"Cluster/people", "PostgreSQL", []string{"people-1"}, "unknown"},
		{"StatefulSet/db", "PostgreSQL", []string{"data-db-0"}, "unknown"},
	}
	if !reflect.DeepEqual(r.Databases, wantDatabases) {
		t.Errorf("databases = %+v", r.Databases)
	}
	if want := []OtherVolume{{"Deployment/web", "import", "hostPath"}}; !reflect.DeepEqual(r.OtherVolumes, want) {
		t.Errorf("other volumes = %+v", r.OtherVolumes)
	}
}

func TestOutputHoldsNoSecretAndNoVerdict(t *testing.T) {
	r := build(t, newFakeAPI(t))
	for _, asJSON := range []bool{false, true} {
		var b bytes.Buffer
		if err := r.write(&b, asJSON); err != nil {
			t.Fatal(err)
		}
		mustContain(t, b.String(), "SMTP_PASSWORD", "db-login", "old-exports") // it is the full report
		if strings.Contains(b.String(), "hunter2") {
			t.Errorf("a secret is printed:\n%s", b.String())
		}
		for _, word := range []string{"passed", "success", "restorable", "verified", "healthy", " OK"} {
			if strings.Contains(strings.ToLower(b.String()), strings.ToLower(word)) {
				t.Errorf("%q suggests that a restore works:\n%s", word, b.String())
			}
		}
	}
	mustContain(t, r.text(),
		"Not a restore test: nothing was restored",
		"NO BACKUP  thumbs",
		"dump age UNKNOWN",
		"(4: 3 with a completed backup recorded, 1 with none, 0 unknown)",
		"data of 2026-12-30 19:00 UTC (16h ago), 500.0 MiB, target default",
		"default: last synced 2026-12-31 11:58 UTC (2m ago)")
}

func TestTargetWarnings(t *testing.T) {
	cases := []struct {
		name         string
		spec, status map[string]any
		want         string
	}{
		{"recent", nil, nil, ""},
		{"stale but available", nil, map[string]any{"lastSyncedAt": "2026-12-30T10:00:00Z"}, "it last synced 26h ago, and should every 5m"},
		{"never", nil, map[string]any{"lastSyncedAt": nil}, "it has never synced"},
		{"polling off", map[string]any{"pollInterval": "0s"}, nil, "it does not sync on a schedule, and last did 2m ago"},
		{"unavailable", nil, map[string]any{"available": false}, "it reports itself unavailable"},
		{"long interval", map[string]any{"pollInterval": "24h0m0s"}, map[string]any{"lastSyncedAt": "2026-12-30T10:00:00Z"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeAPI(t)
			target := f.object(t, "BackupTarget", "default")
			maps.Copy(target["spec"].(map[string]any), c.spec)
			maps.Copy(target["status"].(map[string]any), c.status)
			r := build(t, f)
			if len(r.Targets) != 1 || r.Targets[0].Warning != c.want {
				t.Fatalf("targets = %+v; want warning %q", r.Targets, c.want)
			}
			if c.want != "" {
				mustContain(t, r.text(), "WARNING    default: "+c.want)
			}
		})
	}
}

// Each resource that cannot be read is stated, and what depends on it is
// null or unknown, never empty or fine.
func TestUnreadableResourcesAreStated(t *testing.T) {
	cases := []struct {
		resource  string
		plural    string
		namespace string
		check     func(*testing.T, Report)
	}{
		{"persistentvolumeclaims", "persistentvolumeclaims", "photos", func(t *testing.T, r Report) {
			if c := claimNamed(t, r, "library"); c.State != StateUnknown || r.UnusedClaims != nil {
				t.Errorf("library = %+v, unused = %+v", c, r.UnusedClaims)
			}
		}},
		{"pods", "pods", "photos", func(t *testing.T, r Report) {
			mustContain(t, r.text(), "Secrets the workloads name (INCOMPLETE")
		}},
		{"deployments.apps", "deployments", "photos", func(t *testing.T, r Report) {
			mustContain(t, r.text(), "Secrets the workloads name (INCOMPLETE")
		}},
		{"statefulsets.apps", "statefulsets", "photos", func(t *testing.T, r Report) {
			mustContain(t, r.text(), "Secrets the workloads name (INCOMPLETE")
		}},
		{"persistentvolumes", "persistentvolumes", "", allUnknown},
		{"volumes.longhorn.io", "volumes", "longhorn-system", allUnknown},
		{"backups.longhorn.io", "backups", "longhorn-system", allUnknown},
		{"backuptargets.longhorn.io", "backuptargets", "longhorn-system", func(t *testing.T, r Report) {
			if r.Targets != nil {
				t.Errorf("targets = %+v; want null", r.Targets)
			}
			mustContain(t, r.text(), "Backup targets: NOT READ")
		}},
	}
	for _, c := range cases {
		for how, wantReason := range map[string]string{
			"forbidden": "forbidden to these credentials",
			"failing":   "the API server answered 500: status 500",
		} {
			t.Run(c.resource+" "+how, func(t *testing.T) {
				f := newFakeAPI(t)
				if how == "forbidden" {
					f.forbid(c.plural)
				} else {
					f.fail[c.plural] = http.StatusInternalServerError
				}
				r := build(t, f)
				if r.Complete {
					t.Error("the report claims to be complete")
				}
				if len(r.NotRead) != 1 || r.NotRead[0].Resource != c.resource || r.NotRead[0].Namespace != c.namespace ||
					r.NotRead[0].Reason != wantReason || r.NotRead[0].Effect == "" {
					t.Errorf("not read = %+v", r.NotRead)
				}
				mustContain(t, r.text(), "INCOMPLETE", "Not read\n  "+c.resource)
				c.check(t, r)
			})
		}
	}
}

func allUnknown(t *testing.T, r Report) {
	t.Helper()
	if len(r.Claims) != 4 {
		t.Errorf("claims = %+v", r.Claims)
	}
	for _, c := range r.Claims {
		if c.State != StateUnknown || c.Reason == "" {
			t.Errorf("claim = %+v; want unknown with a reason", c)
		}
	}
}

func TestNoWorkloadRead(t *testing.T) {
	f := newFakeAPI(t)
	for _, plural := range []string{"pods", "deployments", "statefulsets"} {
		f.forbid(plural)
	}
	r := build(t, f)
	if r.Secrets != nil || r.ConfigMaps != nil || r.Databases != nil || r.Literals != nil || r.OtherVolumes != nil {
		t.Errorf("a list that was not read is not null: %+v", r)
	}
	mustContain(t, r.text(), "Secrets the workloads name: NOT READ", "ConfigMaps the workloads name: NOT READ")
}

func TestClaimsThatCannotBeJudged(t *testing.T) {
	f := newFakeAPI(t)
	f.object(t, "PersistentVolumeClaim", "library")["spec"].(map[string]any)["volumeName"] = ""
	f.object(t, "PersistentVolume", "pvc-2f0e")["spec"].(map[string]any)["csi"].(map[string]any)["driver"] = "nfs.csi.k8s.io"
	delete(f.object(t, "PersistentVolume", "pvc-3f0e")["spec"].(map[string]any), "csi")
	f.objects = slices.DeleteFunc(f.objects, func(o map[string]any) bool {
		return o["kind"] == "PersistentVolumeClaim" && field(o, "metadata", "name") == "people-1"
	})
	r := build(t, f)
	for name, want := range map[string]string{
		"library":   "the claim is bound to no volume",
		"thumbs":    "no backup source supported here covers this type of volume (nfs.csi.k8s.io)",
		"data-db-0": "no backup source supported here covers this type of volume",
		"people-1":  "the namespace has no claim of this name",
	} {
		if c := claimNamed(t, r, name); c.State != StateUnknown || c.Reason != want {
			t.Errorf("%s = %+v; want unknown, %q", name, c, want)
		}
	}
	if r.Complete {
		t.Error("the report claims to be complete")
	}
}

// Longhorn in another namespace answers with an empty list.
func TestLonghornElsewhereIsNotNoBackup(t *testing.T) {
	f := newFakeAPI(t)
	f.objects = slices.DeleteFunc(f.objects, func(o map[string]any) bool { return o["apiVersion"] == "longhorn.io/v1beta2" })
	r := build(t, f)
	allUnknown(t, r)
	mustContain(t, claimNamed(t, r, "library").Reason, "is Longhorn installed there?")
}

func TestBackupBeingDeletedIsNotCounted(t *testing.T) {
	f := newFakeAPI(t)
	f.object(t, "Backup", "backup-a2")["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-31T11:00:00Z"
	if c := claimNamed(t, build(t, f), "library"); c.Backup == nil || c.Backup.Name != "backup-a1" {
		t.Errorf("library = %+v", c)
	}
}

func TestMissingDataTimeIsStated(t *testing.T) {
	f := newFakeAPI(t)
	delete(f.object(t, "Backup", "backup-c1")["status"].(map[string]any), "snapshotCreatedAt")
	r := build(t, f)
	if c := claimNamed(t, r, "data-db-0"); c.State != StateBackup || c.Backup.DataTime != nil {
		t.Errorf("data-db-0 = %+v", c)
	}
	mustContain(t, r.text(), "data-db-0: time of the data NOT RECORDED")
}

func TestExitCodes(t *testing.T) {
	noEnv := func(string) string { return "" }
	run := func(f *fakeAPI, args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := Main(t.Context(), append([]string{"--kubeconfig", f.kubeconfig(t)}, args...), noEnv, &out, &errOut)
		return code, out.String(), errOut.String()
	}

	f := newFakeAPI(t)
	code, out, _ := run(f, "--namespace", "photos", "--json")
	var got struct {
		RestoreTested *bool           `json:"restore_tested"`
		Complete      bool            `json:"complete"`
		Claims        json.RawMessage `json:"claims"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || code != ExitComplete || !got.Complete ||
		got.RestoreTested == nil || *got.RestoreTested || !bytes.Contains(got.Claims, []byte("backup-a2")) {
		t.Errorf("complete: exit %d, %v, %s", code, err, out)
	}

	f.forbid("backups")
	if code, out, _ = run(f, "--namespace", "photos"); code != ExitIncomplete || !strings.Contains(out, "INCOMPLETE") {
		t.Errorf("incomplete: exit %d, %s", code, out)
	}

	// Every read is forbidden in a namespace without the role.
	if code, out, _ = run(f, "--namespace", "other"); code != ExitNothing || !strings.Contains(out, "NOTHING READ") {
		t.Errorf("nothing read: exit %d, %s", code, out)
	}

	f = newFakeAPI(t)
	f.objects = nil
	if code, out, _ = run(f, "--namespace", "photos"); code != ExitNothing || !strings.Contains(out, "NOTHING FOUND") {
		t.Errorf("nothing found: exit %d, %s", code, out)
	}
	if code, _, errOut := run(f); code != ExitNothing || !strings.Contains(errOut, "--namespace is required") {
		t.Errorf("usage: exit %d, %s", code, errOut)
	}
	if code := Main(t.Context(), []string{"--help"}, noEnv, io.Discard, io.Discard); code != 0 {
		t.Errorf("help: exit %d", code)
	}
}

func TestDatabaseEngine(t *testing.T) {
	for image, want := range map[string]string{
		"postgres": "PostgreSQL",
		"registry.internal:5000/db/pgvector:pg18":  "PostgreSQL",
		"docker.io/library/mariadb:12@sha256:00":   "MariaDB",
		"mysql:9":                                  "MySQL",
		"quay.io/prometheus/postgres-exporter:v1":  "",
		"ghcr.io/cloudnative-pg/postgres-operator": "",
		"registry.internal/mysql/web:1":            "",
	} {
		if got := databaseEngine(image); got != want {
			t.Errorf("databaseEngine(%q) = %q; want %q", image, got, want)
		}
	}
}

func TestHoldsSecret(t *testing.T) {
	for _, c := range []struct {
		name, value string
		want        bool
	}{
		{"API_TOKEN", "abc", true},
		{"API_TOKEN", "", false},
		{"API_TOKEN", "$(TOKEN_FROM_SECRET)", false},
		{"API_TOKEN_FILE", "/run/secrets/token", false},
		{"DSN", "postgres://a:b@db/x", true},
		{"DSN", "postgres://a:$(PW)@db/x", false},
		{"OPTIONS", "--password=abc", true},
		{"TZ", "Etc/UTC", false},
	} {
		if got := holdsSecret(c.name, c.value); got != c.want {
			t.Errorf("holdsSecret(%q, %q) = %v", c.name, c.value, got)
		}
	}
}
