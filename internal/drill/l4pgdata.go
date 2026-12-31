// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/aimd54/refloat/internal/closure"
)

// withPGData returns a postgres server started the official image's way with
// PGData filled in, from its own environment or the image's.
func (ct l4Container) withPGData(ctx context.Context, docker *DockerRunner) (l4Container, error) {
	if !ct.relaxesDBAuth() {
		return ct, nil
	}
	dir := ct.envValue("PGDATA")
	if dir == "" {
		env, err := docker.ImageEnv(ctx, ct.imageRef())
		if err != nil {
			return ct, err
		}
		dir = l4Container{Env: env}.envValue("PGDATA")
	}
	if path.IsAbs(dir) {
		ct.PGData = path.Clean(dir)
	}
	return ct, nil
}

// pgDataDirFlag returns the data directory set on the server's command line,
// "" when there is none. The last one wins, as in postgres.
func (ct l4Container) pgDataDirFlag() string {
	dir := ""
	for i, arg := range ct.Cmd {
		value, next := "", ""
		if i+1 < len(ct.Cmd) {
			next = ct.Cmd[i+1]
		}
		switch {
		case arg == "-D":
			value = next
		case arg == "-c":
			if v, ok := strings.CutPrefix(next, "data_directory="); ok {
				value = v
			}
		case strings.HasPrefix(arg, "-D"):
			value = arg[len("-D"):]
		default:
			for _, prefix := range []string{"-cdata_directory=", "--data_directory=", "--data-directory="} {
				if v, ok := strings.CutPrefix(arg, prefix); ok {
					value = v
				}
			}
		}
		if path.IsAbs(value) {
			dir = path.Clean(value)
		}
	}
	return dir
}

// pgDataDir returns where the postgres server keeps its data, "" when it is
// not known.
func (ct l4Container) pgDataDir() string {
	if dir := ct.pgDataDirFlag(); dir != "" {
		return dir
	}
	return ct.PGData
}

// mountOf returns the mount point closest to the directory, "" when the
// directory is on no mount.
func (ct l4Container) mountOf(dir string) string {
	closest, dest := "", ""
	for _, mnt := range ct.Mounts {
		if at := path.Clean(mnt.Dest); holdsPath(at, dir) && len(at) > len(closest) {
			closest, dest = at, mnt.Dest
		}
	}
	return dest
}

// holdsPath reports whether the clean path p is dir or lies below it.
func holdsPath(dir, p string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// pgVersionScript succeeds when the directory $1 holds a cluster, by the test
// the official entrypoint makes. A symbolic link on the way counts as one: it
// can point to a path that exists only in the server's container.
const pgVersionScript = `[ -s "$1/PG_VERSION" ] && exit 0
dir=$1
while [ "$dir" != / ]; do [ -L "$dir" ] && exit 0; dir=$(dirname "$dir"); done
exit 3`

// checkRestoredClusters looks for a database cluster in the mapped data
// directory of every postgres server, where the official entrypoint would
// otherwise create an empty one. A directory is mapped too when a volume
// that no backup covers hides it below a mapped mount. A server that the dump
// goes to can do without a cluster; any other fails the drill.
func checkRestoredClusters(ctx context.Context, docker *DockerRunner, utilID string, plan *l4Plan, dumpServer *l4Container, rc *runContext) error {
	for _, ct := range plan.Containers {
		if ct.PGData == "" || ct.pgDataDirFlag() != "" {
			continue
		}
		dest := ct.mountOf(ct.PGData)
		vol := plan.volume(plan.mounts[ct.Name][dest])
		hidden := ""
		if vol == nil {
			for at, name := range plan.mounts[ct.Name] {
				if holdsPath(path.Clean(at), ct.PGData) {
					vol, hidden = plan.volume(name), fmt.Sprintf("; the server keeps it in the volume mounted at %s, which no backup covers", dest)
				}
			}
		}
		if vol == nil {
			continue
		}
		if !vol.dropped && hidden == "" {
			rel := strings.TrimPrefix(ct.PGData, path.Clean(dest))
			out, code, err := docker.Exec(ctx, utilID, []string{"sh", "-c", pgVersionScript, "sh", path.Join(vol.UtilPath(), rel)}, nil, nil)
			switch {
			case err != nil || (code != 0 && code != 3):
				if ctx.Err() != nil {
					return failf(FailBudget, "budget exceeded while looking for the data of %s", ct.Name)
				}
				return failf(FailInternal, "look for the data directory of %s: exit %d: %v %s", ct.Name, code, err, out)
			case code == 0:
				continue
			}
		}
		if plan.noCluster == nil {
			plan.noCluster = map[string]bool{}
		}
		plan.noCluster[ct.Name] = true
		detail := fmt.Sprintf("%s: snapshot %s holds no PostgreSQL data directory for %s%s", ct.Name, shortSnap(vol.snapshotID), ct.PGData, hidden)
		if dumpServer != nil && dumpServer.Name == ct.Name {
			rc.evidence.Step("restore", detail+"; the database comes from the dump", vol.DumpPath, nil)
			continue
		}
		err := failf(FailSnapshotMissing,
			"%s, so it would start with an empty database; check that the backup job covers and can read that directory (backup path %s)",
			detail, vol.DumpPath)
		rc.evidence.Step("restore", detail, vol.DumpPath, err)
		return err
	}
	return nil
}

// unmappedMounts returns the mounts no confirmed mapping covers. Those of a
// postgres server with a known data directory tell whether they hold it.
func (p *l4Plan) unmappedMounts() []closure.Mount {
	mounts := slices.Clone(p.unmapped)
	for i, m := range mounts {
		for _, ct := range p.Containers {
			dir := ct.pgDataDir()
			if ct.Name != m.Container || !ct.isPostgres() || dir == "" {
				continue
			}
			mounts[i].Content = closure.ContentNoDatabase
			if ct.mountOf(dir) == m.Dest {
				mounts[i].Content = closure.ContentPostgres
			}
		}
	}
	return mounts
}
