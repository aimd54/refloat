// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package kubereport

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// output is what the command printed for one run.
type output struct {
	code                  int
	text, stderr, rawJSON string
	json                  map[string]any
}

// runCommand runs kube-report on the fixtures twice, as text and as JSON.
// The backup target synced a minute ago unless a test says otherwise.
func runCommand(t *testing.T, f *fakeAPI, args ...string) output {
	t.Helper()
	var out output
	args = append([]string{"--namespace", "photos", "--kubeconfig", f.kubeconfig(t)}, args...)
	noEnv := func(string) string { return "" }
	var text, raw, stderr bytes.Buffer
	out.code = Main(t.Context(), args, noEnv, &text, &stderr)
	if code := Main(t.Context(), append(args, "--json"), noEnv, &raw, &bytes.Buffer{}); code != out.code {
		t.Errorf("exit %d as text, %d as JSON", out.code, code)
	}
	out.text, out.stderr, out.rawJSON = text.String(), stderr.String(), raw.String()
	if raw.Len() > 0 {
		if err := json.Unmarshal(raw.Bytes(), &out.json); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func freshAPI(t *testing.T) *fakeAPI {
	f := newFakeAPI(t)
	f.object(t, "BackupTarget", "default")["status"].(map[string]any)["lastSyncedAt"] = ago(time.Minute)
	return f
}

func ago(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }

func part(o map[string]any, keys ...string) map[string]any { return field(o, keys...).(map[string]any) }

// claimLine returns the lines of the text report about one claim.
func (o output) claimLine(t *testing.T, claim string) string {
	t.Helper()
	lines := strings.Split(o.text, "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, " "+claim+": ") })
	if i < 0 {
		t.Fatalf("no line for claim %s in:\n%s", claim, o.text)
	}
	end := i + 1
	for end < len(lines) && strings.HasPrefix(lines[end], "      ") {
		end++
	}
	return strings.Join(lines[i:end], "\n")
}

func mustBeIncomplete(t *testing.T, o output) {
	t.Helper()
	if o.code != ExitIncomplete || o.json["complete"] != false {
		t.Errorf("exit %d, complete %v; want an incomplete report:\n%s", o.code, o.json["complete"], o.text)
	}
}

func TestFixturesAreComplete(t *testing.T) {
	if o := runCommand(t, freshAPI(t)); o.code != ExitComplete || o.json["complete"] != true {
		t.Errorf("exit %d, %s", o.code, o.text)
	}
}

func TestVolumeOfAnotherClaimIsUnknown(t *testing.T) {
	for name, change := range map[string]func(ref, claim map[string]any){
		"namespace": func(ref, _ map[string]any) { ref["namespace"] = "other" },
		"name":      func(ref, _ map[string]any) { ref["name"] = "thumbs" },
		"uid":       func(ref, claim map[string]any) { ref["uid"], claim["uid"] = "u-1", "u-2" },
	} {
		t.Run(name, func(t *testing.T) {
			f := freshAPI(t)
			change(part(f.object(t, "PersistentVolume", "pvc-1f0e"), "spec", "claimRef"),
				part(f.object(t, "PersistentVolumeClaim", "library"), "metadata"))
			o := runCommand(t, f)
			mustContain(t, o.claimLine(t, "library"), "UNKNOWN", "is not bound to this claim")
			mustBeIncomplete(t, o)
		})
	}
	t.Run("no claimRef", func(t *testing.T) {
		f := freshAPI(t)
		delete(part(f.object(t, "PersistentVolume", "pvc-1f0e"), "spec"), "claimRef")
		o := runCommand(t, f)
		mustContain(t, o.claimLine(t, "library"), "UNKNOWN", "is not bound to this claim")
		mustBeIncomplete(t, o)
	})
	t.Run("same uid", func(t *testing.T) {
		f := freshAPI(t)
		part(f.object(t, "PersistentVolume", "pvc-1f0e"), "spec", "claimRef")["uid"] = "u-1"
		part(f.object(t, "PersistentVolumeClaim", "library"), "metadata")["uid"] = "u-1"
		if o := runCommand(t, f); o.code != ExitComplete {
			t.Errorf("exit %d, %s", o.code, o.text)
		}
	})
}

func TestBackupOfAnotherVolumeIsNotCounted(t *testing.T) {
	t.Run("status names another volume", func(t *testing.T) {
		f := freshAPI(t)
		part(f.object(t, "Backup", "backup-a2"), "status")["volumeName"] = "pvc-9f0e"
		o := runCommand(t, f)
		if strings.Contains(o.rawJSON, "backup-a2") {
			t.Errorf("backup-a2 is counted: %s", o.rawJSON)
		}
		mustContain(t, o.claimLine(t, "library"), "recorded", "1 backup record names another volume and is not counted")
		mustBeIncomplete(t, o)
	})
	t.Run("the only backup", func(t *testing.T) {
		f := freshAPI(t)
		part(f.object(t, "Backup", "backup-d1"), "status")["volumeName"] = "pvc-9f0e"
		o := runCommand(t, f)
		mustContain(t, o.claimLine(t, "people-1"), "NO BACKUP", "names another volume")
		mustBeIncomplete(t, o)
	})
	t.Run("another label", func(t *testing.T) {
		f := freshAPI(t)
		f.ignoreSelector = true
		for _, kind := range []string{"backup-a1", "backup-a2", "backup-c1", "backup-d1"} {
			delete(part(f.object(t, "Backup", kind), "status"), "volumeName")
		}
		o := runCommand(t, f)
		mustContain(t, o.text, "NO BACKUP  old-exports")
		mustBeIncomplete(t, o)
	})
}

func TestUnknownTargetIsStated(t *testing.T) {
	const want = "backup target is not known, so this may be out of date"
	f := freshAPI(t)
	delete(part(f.object(t, "Volume", "pvc-1f0e"), "spec"), "backupTargetName")
	for _, name := range []string{"backup-a1", "backup-a2"} {
		delete(part(f.object(t, "Backup", name), "status"), "backupTargetName")
		delete(part(f.object(t, "Backup", name), "metadata", "labels"), "backup-target")
	}
	o := runCommand(t, f)
	mustContain(t, o.claimLine(t, "library"), want)
	mustContain(t, o.rawJSON, want)
	mustBeIncomplete(t, o)

	f = freshAPI(t)
	delete(part(f.object(t, "Volume", "pvc-5f0e"), "spec"), "backupTargetName")
	o = runCommand(t, f)
	mustContain(t, o.claimLine(t, "old-exports"), "NO BACKUP", want)
	mustBeIncomplete(t, o)

	// The label and the status disagree.
	f = freshAPI(t)
	part(f.object(t, "Backup", "backup-a2"), "metadata", "labels")["backup-target"] = "elsewhere"
	o = runCommand(t, f)
	mustContain(t, o.claimLine(t, "library"), want)
	mustBeIncomplete(t, o)
}

func TestMissingTargetIsIncomplete(t *testing.T) {
	f := freshAPI(t)
	part(f.object(t, "BackupTarget", "default"), "metadata")["name"] = "renamed"
	o := runCommand(t, f)
	mustContain(t, o.text, "WARNING    default: this target no longer exists")
	mustBeIncomplete(t, o)
}

// New backups go to the volume's own target, even when the newest one so
// far is on another.
func TestTargetOfTheVolumeIsJudgedToo(t *testing.T) {
	f := freshAPI(t)
	part(f.object(t, "Volume", "pvc-1f0e"), "spec")["backupTargetName"] = "second"
	f.objects = append(f.objects, map[string]any{
		"apiVersion": "longhorn.io/v1beta2", "kind": "BackupTarget",
		"metadata": map[string]any{"name": "second", "namespace": "longhorn-system"},
		"spec":     map[string]any{"pollInterval": "5m0s"},
		"status":   map[string]any{"available": true, "lastSyncedAt": ago(30 * time.Hour)},
	})
	mustContain(t, runCommand(t, f).text, "WARNING    second: it last synced 30h ago")
}

func TestSyncInTheFutureIsAWarning(t *testing.T) {
	f := freshAPI(t)
	part(f.object(t, "BackupTarget", "default"), "status")["lastSyncedAt"] = ago(-48 * time.Hour)
	mustContain(t, runCommand(t, f).text, "WARNING    default: its last sync is in the future")
}

func TestUnusedClaimsCountForCompleteness(t *testing.T) {
	f := freshAPI(t)
	delete(part(f.object(t, "PersistentVolumeClaim", "old-exports"), "spec"), "volumeName")
	o := runCommand(t, f)
	mustContain(t, o.text, "UNKNOWN    old-exports")
	mustBeIncomplete(t, o)
}

func TestTextFromTheAPICannotForgeALine(t *testing.T) {
	const forged = "x\n  recorded   library: data of today\x1b[2K\r\u202e\u2028\u0085\u200b"
	f := freshAPI(t)
	part(f.object(t, "PersistentVolumeClaim", "old-exports"), "metadata")["name"] = forged
	part(f.object(t, "PersistentVolume", "pvc-5f0e"), "spec", "claimRef")["name"] = forged
	pod := part(f.object(t, "Deployment", "web"), "spec", "template", "spec")
	pod["containers"].([]any)[0].(map[string]any)["name"] = forged
	pod["imagePullSecrets"] = []any{map[string]any{"name": forged}}
	pod["volumes"] = append(pod["volumes"].([]any), map[string]any{"name": forged, forged: map[string]any{}})
	f.fail["statefulsets"], f.message = http.StatusTeapot, forged
	o := runCommand(t, f)
	if n := strings.Count(o.text, "\n  recorded   library:"); n != 1 {
		t.Errorf("%d lines say that library is recorded:\n%s", n, o.text)
	}
	for _, s := range []string{o.text, o.rawJSON, o.stderr} {
		if i := strings.IndexFunc(s, func(r rune) bool { return r != '\n' && (r < ' ' || r > '~') }); i >= 0 {
			t.Errorf("character %q is printed raw", s[i:min(i+4, len(s))])
		}
	}
	mustContain(t, o.text, `x\u000a  recorded   library: data of today\u001b[2K\u000d\u202e\u2028\u0085\u200b`)
	// JSON keeps the exact string.
	if last := o.json["unused_claims"].([]any); !slices.ContainsFunc(last, func(c any) bool { return c.(map[string]any)["name"] == forged }) {
		t.Errorf("unused claims = %v", last)
	}
}

func TestTokenIsNeverPrinted(t *testing.T) {
	f := freshAPI(t)
	f.fail["pods"], f.message = http.StatusBadGateway, "bad header: Authorization: Bearer "+testToken+" "+strings.Repeat("y", 5000)
	o := runCommand(t, f)
	mustContain(t, o.text, "502: bad header")
	if strings.Contains(o.text+o.rawJSON+o.stderr, testToken) {
		t.Errorf("the token is printed:\n%s", o.text)
	}
	if strings.Contains(o.text, strings.Repeat("y", 1000)) {
		t.Error("a message of the server is printed at any length")
	}
}

func TestNewerBackupsThatDidNotCompleteAreStated(t *testing.T) {
	f := freshAPI(t)
	failed := map[string]any{
		"apiVersion": "longhorn.io/v1beta2", "kind": "Backup",
		"metadata": map[string]any{
			"name": "backup-a4", "namespace": "longhorn-system", "creationTimestamp": "2026-12-31T11:59:30Z",
			"labels": map[string]any{"backup-volume": "pvc-1f0e", "backup-target": "default"},
		},
		"status": map[string]any{"state": "Error"},
	}
	f.objects = append(f.objects, failed)
	o := runCommand(t, f)
	mustContain(t, o.claimLine(t, "library"), "recorded", "2 newer backups did not complete; the newest is in state Error")
	mustContain(t, o.rawJSON, `"newer_not_completed": {`, `"count": 2`, `"newest_state": "Error"`)
	mustContain(t, o.claimLine(t, "thumbs"), "1 recorded, none completed; the newest is in state Error")

	// An older failure says nothing about the newest backup.
	part(failed, "metadata")["creationTimestamp"] = "2026-12-01T00:00:00Z"
	mustContain(t, runCommand(t, f).claimLine(t, "library"), "1 newer backup did not complete; the newest is in state InProgress")
}

func TestCompletedBackupWithAnErrorIsStated(t *testing.T) {
	f := freshAPI(t)
	part(f.object(t, "Backup", "backup-a2"), "status")["error"] = "cannot read --password hunter2-error"
	o := runCommand(t, f)
	mustContain(t, o.claimLine(t, "library"), "recorded", "records an error for this backup too: cannot read")
	if strings.Contains(o.text+o.rawJSON, "hunter2") {
		t.Errorf("a secret is printed:\n%s", o.text)
	}
	mustBeIncomplete(t, o)
}

func TestMissingDataTimeIsIncomplete(t *testing.T) {
	// backup-a2 may be newer than the backup reported.
	f := freshAPI(t)
	part(f.object(t, "Backup", "backup-a2"), "status")["snapshotCreatedAt"] = "yesterday"
	o := runCommand(t, f)
	mustContain(t, o.claimLine(t, "library"), "1 completed backup has no data time")
	mustBeIncomplete(t, o)
}

func TestExpectedClaimsOfAStatefulSet(t *testing.T) {
	f := freshAPI(t)
	spec := part(f.object(t, "StatefulSet", "db"), "spec")
	spec["replicas"] = 3
	o := runCommand(t, f)
	mustContain(t, o.claimLine(t, "data-db-0"), "recorded")
	for _, name := range []string{"data-db-1", "data-db-2"} {
		mustContain(t, o.claimLine(t, name), "UNKNOWN", "no claim of this name", "StatefulSet/db")
	}
	mustBeIncomplete(t, o)

	// Without the field, a StatefulSet has one replica.
	delete(spec, "replicas")
	spec["ordinals"] = map[string]any{"start": 5}
	mustContain(t, runCommand(t, f).claimLine(t, "data-db-5"), "UNKNOWN")

	spec["replicas"] = 2000000000
	o = runCommand(t, f)
	mustContain(t, o.text, "StatefulSet/db asks for 2000000000 replicas")
	mustBeIncomplete(t, o)
}

func TestSectionsOfAPartialReadAreMarked(t *testing.T) {
	titles := []string{
		"Claims of the workloads", "Claims that no workload seen here uses", "Backup targets",
		"Secrets the workloads name", "ConfigMaps the workloads name",
		"What looks like a secret written in a manifest", "Databases", "Volumes that are not claims",
	}
	section := func(text, title string) string {
		_, rest, found := strings.Cut(text, "\n"+title)
		if !found {
			return ""
		}
		head, _, _ := strings.Cut(rest, "\n")
		return title + head
	}
	t.Run("all read", func(t *testing.T) {
		f := freshAPI(t)
		f.objects = slices.DeleteFunc(f.objects, func(o map[string]any) bool { return o["kind"] != "Deployment" })
		part(f.object(t, "Deployment", "web"), "spec", "template")["spec"] = map[string]any{}
		o := runCommand(t, f)
		for _, title := range titles {
			if head := section(o.text, title); head == "" || strings.Contains(head, "INCOMPLETE") {
				t.Errorf("section %q = %q", title, head)
			}
		}
	})
	t.Run("one workload list", func(t *testing.T) {
		f := freshAPI(t)
		f.forbid("deployments")
		o := runCommand(t, f)
		for _, title := range titles {
			if title == "Backup targets" {
				continue
			}
			if head := section(o.text, title); !strings.Contains(head, "INCOMPLETE") {
				t.Errorf("section %q = %q", title, head)
			}
		}
	})
	t.Run("no workload list", func(t *testing.T) {
		f := freshAPI(t)
		for _, plural := range []string{"deployments", "statefulsets", "pods"} {
			f.forbid(plural)
		}
		o := runCommand(t, f)
		for _, title := range titles {
			want := "NOT READ"
			if strings.HasPrefix(title, "Claims that no") {
				want = "INCOMPLETE"
			} else if title == "Backup targets" {
				continue
			}
			if head := section(o.text, title); !strings.Contains(head, want) {
				t.Errorf("section %q = %q; want %s", title, head, want)
			}
		}
		if claims, ok := o.json["claims"]; !ok || claims != nil {
			t.Errorf("claims = %v; want null", claims)
		}
	})
	t.Run("claims", func(t *testing.T) {
		f := freshAPI(t)
		f.forbid("persistentvolumeclaims")
		mustContain(t, section(runCommand(t, f).text, "Claims that no workload seen here uses"), "NOT READ")
	})
}

func TestSecretsInProbesAndHooks(t *testing.T) {
	header := func(name, value string) map[string]any {
		return map[string]any{"httpGet": map[string]any{"path": "/", "httpHeaders": []any{map[string]any{"name": name, "value": value}}}}
	}
	f := freshAPI(t)
	c := part(f.object(t, "Deployment", "web"), "spec", "template", "spec")["containers"].([]any)[0].(map[string]any)
	c["livenessProbe"] = header("Authorization", "Bearer hunter2-a")
	c["readinessProbe"] = header("Cookie", "session=hunter2-b")
	c["startupProbe"] = map[string]any{"httpGet": map[string]any{"path": "/up?token=hunter2-c"}}
	c["lifecycle"] = map[string]any{
		"postStart": map[string]any{"exec": map[string]any{"command": []any{"login", "--password", "hunter2-d"}}},
		"preStop":   header("X-Api-Key", "hunter2-e"),
	}
	o := runCommand(t, f)
	mustContain(t, o.text, "container web: livenessProbe header Authorization", "readinessProbe header Cookie",
		"startupProbe path", "postStart command", "preStop header X-Api-Key")
	if strings.Contains(o.text+o.rawJSON, "hunter2") {
		t.Errorf("a secret is printed:\n%s", o.text)
	}
}

func TestConnectionWarnings(t *testing.T) {
	f := freshAPI(t)
	run := func(cluster, user string) (int, string, string, string) {
		file := t.TempDir() + "/config"
		writeFile(t, file, fmt.Sprintf(`current-context: m
contexts: [{name: m, context: {cluster: c, user: u}}]
clusters: [{name: c, cluster: {server: %q%s}}]
users: [{name: u, user: {%s}}]
`, f.URL, cluster, user))
		var text, raw, stderr bytes.Buffer
		noEnv := func(string) string { return "" }
		code := Main(t.Context(), []string{"--namespace", "photos", "--kubeconfig", file}, noEnv, &text, &stderr)
		Main(t.Context(), []string{"--namespace", "photos", "--kubeconfig", file, "--json"}, noEnv, &raw, &bytes.Buffer{})
		return code, text.String(), stderr.String(), raw.String()
	}
	const unverified = "the server's certificate was not verified"
	code, text, stderr, raw := run(", insecure-skip-tls-verify: true", "token: "+testToken)
	if code != ExitComplete {
		t.Errorf("exit %d", code)
	}
	mustContain(t, text, "WARNING: "+unverified)
	mustContain(t, stderr, unverified)
	mustContain(t, raw, unverified, `"server_authenticated": false`)

	for _, user := range []string{"", "tokn: " + testToken} {
		code, text, stderr, _ := run(", insecure-skip-tls-verify: true", user)
		if code != ExitNothing {
			t.Errorf("exit %d", code)
		}
		mustContain(t, text, "no credentials were found")
		mustContain(t, stderr, "no credentials were found")
	}
	if o := runCommand(t, f); strings.Contains(o.text, "verified") || o.json["server_authenticated"] != true {
		t.Errorf("a verified server: %s", o.text)
	}
}

func TestDeadline(t *testing.T) {
	f := freshAPI(t)
	f.delay = 300 * time.Millisecond
	start := time.Now()
	o := runCommand(t, f, "--timeout", "700ms")
	if o.code != ExitIncomplete && o.code != ExitNothing {
		t.Errorf("exit %d", o.code)
	}
	mustContain(t, o.text, "the time limit of the run passed")
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("two runs took %s", d)
	}
}
