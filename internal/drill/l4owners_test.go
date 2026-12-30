// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/kopia"
	"github.com/aimd54/refloat/internal/restic"
)

// ownedTree is a volume whose entries belong to several users. A name
// ending in a slash is a directory.
var ownedTree = []struct {
	name     string
	mode     int64
	uid, gid int
}{
	{"./", 0o755, 33, 34},
	{"index.html", 0o644, 1000, 1000},
	{"root.conf", 0o600, 0, 0},
	{"db/", 0o700, 999, 998},
	{"db/base/", 0o2750, 999, 70},
	{"db/base/1", 0o600, 70, 70},
	{"db/locked/", 0o000, 5, 6},
	{"shared/", 0o1777, 65534, 65534},
	{"shared/with space", 0o640, 101, 102},
	{"shared/large id", 0o644, 300000, 300001},
}

// ownedRepos backs up ownedTree, placed at /srv/demo/html, with restic and
// kopia as root inside a drill container, and returns the directory that
// holds a copy of both repositories, named by their kind.
func ownedRepos(t *testing.T, docker *DockerRunner) string {
	t.Helper()
	ctx := t.Context()
	if err := docker.EnsureImage(ctx, DefaultUtilityImage); err != nil {
		t.Fatal(err)
	}
	const name = "rf-drill-test-owners"
	netID, err := docker.CreateNetwork(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = docker.RemoveNetwork(context.Background(), netID) }()
	id, err := docker.CreateContainer(ctx, ContainerSpec{
		Name: name, Image: DefaultUtilityImage, Network: name, Entrypoint: []string{"sleep", "600"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = docker.RemoveContainer(context.Background(), id) }()
	if err := docker.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}

	var in bytes.Buffer
	tw := tar.NewWriter(&in)
	add := func(hdr tar.Header, content []byte) {
		t.Helper()
		hdr.Typeflag, hdr.Size = tar.TypeReg, int64(len(content))
		if strings.HasSuffix(hdr.Name, "/") {
			hdr.Typeflag = tar.TypeDir
		}
		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	for kind, resolve := range map[string]func(string) (string, error){
		backup.KindRestic: restic.ResolveBinary, backup.KindKopia: kopia.ResolveBinary,
	} {
		bin, err := resolve("")
		if err != nil {
			t.Skipf("%s unavailable (run `make tools`): %v", kind, err)
		}
		content, err := os.ReadFile(bin)
		if err != nil {
			t.Fatal(err)
		}
		add(tar.Header{Name: "usr/local/bin/" + kind, Mode: 0o755}, content)
	}
	for _, e := range ownedTree {
		var content []byte
		if !strings.HasSuffix(e.name, "/") {
			content = []byte(e.name)
		}
		add(tar.Header{Name: "srv/demo/html/" + strings.TrimPrefix(e.name, "./"), Mode: e.mode, Uid: e.uid, Gid: e.gid}, content)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := docker.CopyTarTo(ctx, id, "/", &in); err != nil {
		t.Fatal(err)
	}
	const script = `set -e
restic init && restic backup /srv/demo
kopia repository create filesystem --path /repos/kopia
kopia snapshot create /srv/demo`
	out, code, err := docker.Exec(ctx, id, []string{"sh", "-c", script}, nil, []string{
		"HOME=/tmp", "RESTIC_REPOSITORY=/repos/restic", "RESTIC_PASSWORD=correct-repo-password",
		"KOPIA_PASSWORD=correct-repo-password", "KOPIA_CHECK_FOR_UPDATES=false",
	})
	if err != nil || code != 0 {
		t.Fatalf("back up the tree: exit %d, %v\n%s", code, err, out)
	}

	res, err := docker.cli.CopyFromContainer(ctx, id, client.CopyFromContainerOptions{SourcePath: "/repos"})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Content.Close()
	dir := t.TempDir()
	tr := tar.NewReader(res.Content)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return filepath.Join(dir, "repos")
		}
		if err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(dir, filepath.FromSlash(path.Clean("/"+hdr.Name)))
		if hdr.Typeflag == tar.TypeDir {
			err = os.MkdirAll(dest, 0o755)
		} else {
			var content []byte
			if content, err = io.ReadAll(tr); err == nil {
				err = os.WriteFile(dest, content, 0o644)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestL4RestoresOwners: the sandbox volume holds the owners and modes of
// the backed-up files, the same from kopia as from restic.
func TestL4RestoresOwners(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()

	repos := ownedRepos(t, docker)
	nodes := func(lab string) []l4Node {
		return []l4Node{{key: "e1/container/demo/web/1", attrs: map[string]any{
			"name": "demo-web-1", "image": "nginx:1.27-alpine", "repo_digest": nginxTestImage,
			"state": "running", "compose_project": "demo", "compose_service": "web",
			"entrypoint": []string{"/bin/sh", "-c"},
			"cmd":        []string{`cd /data && find . -exec stat -c '%u:%g %a %n' {} +; exec sleep 2147483647`},
			"mounts": []map[string]any{
				{"type": "bind", "source": lab + "/html", "destination": "/data", "rw": true},
			},
		}}}
	}
	var want []string
	for _, e := range ownedTree {
		name := strings.TrimSuffix("./"+strings.TrimPrefix(e.name, "./"), "/")
		want = append(want, fmt.Sprintf("%d:%d %o %s", e.uid, e.gid, e.mode, name))
	}
	slices.Sort(want)

	restored := map[string][]string{}
	for _, kind := range []string{backup.KindRestic, backup.KindKopia} {
		h := newL4RepoHarness(t, t.TempDir(), "/srv/demo", kind, filepath.Join(repos, kind), nodes, []string{"html"})
		run := h.runDrill(t, 4)
		if run.Status != "passed" {
			t.Fatalf("L4 from %s = %s (%s): %s", kind, run.Status, run.FailureKind, run.Summary)
		}
		got := strings.Split(strings.TrimSpace(bundleText(t, &run, "logs-web.txt")), "\n")
		slices.Sort(got)
		restored[kind] = got
		if !slices.Equal(got, want) {
			t.Errorf("volume from %s = %q\nwant %q", kind, got, want)
		}
	}
	if !slices.Equal(restored[backup.KindKopia], restored[backup.KindRestic]) {
		t.Errorf("volume from kopia = %q\nfrom restic = %q", restored[backup.KindKopia], restored[backup.KindRestic])
	}
}
