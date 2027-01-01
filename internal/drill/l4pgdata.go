// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"cmp"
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

// lostDir is a data directory that no mapping covers, or that came back
// without a database.
type lostDir struct {
	detail     string // for the transcript and the failure
	fix        string
	backupPath string // empty when no mapping covers the directory
}

// findLostData looks for a restored database in the data directory of every
// server whose official entrypoint would otherwise create an empty one, and
// records those without in plan.lostData. It fills in where MariaDB and MySQL
// servers keep their data. sandbox is the prefix of the drill's object names.
func findLostData(ctx context.Context, docker *DockerRunner, utilID, sandbox, network string, plan *l4Plan, rc *runContext) error {
	for i := range plan.Containers {
		ct := &plan.Containers[i]
		var dir, engine string
		var found bool
		var err error
		switch {
		case ct.relaxesDBAuth():
			dir, engine = ct.pgDataDir(), "PostgreSQL"
		case ct.relaxesMySQLAuth():
			engine = "MariaDB or MySQL"
			if dir, found, err = findMySQLData(ctx, docker, sandbox, network, *ct, plan); err != nil {
				return lookFailed(ctx, ct.Name, err)
			}
			ct.MySQLData = dir
		}
		if dir == "" {
			continue
		}
		vol, hiddenBy := plan.mappedVolume(*ct, dir)
		if vol == nil {
			source, mounted := ct.mountSource(dir)
			if !mounted {
				// A tmpfs is not among the observed mounts.
				rc.evidence.Step("restore", fmt.Sprintf("%s: its data directory %s is on no observed volume, so no backup of it is expected", ct.Name, dir), "", nil)
				continue
			}
			plan.setLost(ct.Name, lostDir{
				detail: fmt.Sprintf("%s: no backup mapping covers its %s data directory %s, and no dump is loaded into it", ct.Name, engine, dir),
				fix:    fmt.Sprintf("back up %s, or a dump of %s, and confirm the mapping", source, ct.Name),
			})
			continue
		}
		if !vol.dropped && hiddenBy == "" {
			if ct.pgDataDirFlag() != "" && ct.isPostgres() {
				continue // the entrypoint does not create this directory
			}
			if ct.isPostgres() {
				if found, err = holdsPGCluster(ctx, docker, utilID, *ct, vol); err != nil {
					return lookFailed(ctx, ct.Name, err)
				}
			}
			if found {
				continue
			}
		}
		detail := fmt.Sprintf("%s: snapshot %s holds no %s data directory for %s", ct.Name, shortSnap(vol.snapshotID), engine, dir)
		if hiddenBy != "" {
			detail += fmt.Sprintf("; the server keeps it in the volume mounted at %s, which no backup covers", hiddenBy)
		}
		plan.setLost(ct.Name, lostDir{
			detail:     detail,
			fix:        fmt.Sprintf("check that the backup job covers and can read that directory (backup path %s)", vol.DumpPath),
			backupPath: vol.DumpPath,
		})
	}
	return nil
}

func (p *l4Plan) setLost(server string, lost lostDir) {
	if p.lostData == nil {
		p.lostData = map[string]lostDir{}
	}
	p.lostData[server] = lost
}

// mountSource returns the host path or volume that holds the directory, and
// whether it is on a mount at all.
func (ct l4Container) mountSource(dir string) (source string, mounted bool) {
	dest := ct.mountOf(dir)
	for _, mnt := range ct.Mounts {
		if mnt.Dest == dest {
			return cmp.Or(mnt.Source, mnt.VolKey, mnt.Dest), true
		}
	}
	return "", false
}

func lookFailed(ctx context.Context, name string, err error) error {
	if ctx.Err() != nil {
		return failf(FailBudget, "budget exceeded while looking for the data of %s", name)
	}
	return failf(FailInternal, "look for the data directory of %s: %v", name, err)
}

// mappedVolume returns the restored volume that should hold the directory,
// nil when no mapping covers it. A directory is mapped too when a volume that
// no backup covers hides it below a mapped mount: hiddenBy is where that
// volume is mounted.
func (p *l4Plan) mappedVolume(ct l4Container, dir string) (vol *l4Volume, hiddenBy string) {
	dest := ct.mountOf(dir)
	if vol = p.volume(p.mounts[ct.Name][dest]); vol != nil {
		return vol, ""
	}
	for at, name := range p.mounts[ct.Name] {
		if holdsPath(path.Clean(at), dir) {
			vol, hiddenBy = p.volume(name), dest
		}
	}
	return vol, hiddenBy
}

// holdsPGCluster reports whether the restored volume holds the cluster of a
// postgres server.
func holdsPGCluster(ctx context.Context, docker *DockerRunner, utilID string, ct l4Container, vol *l4Volume) (bool, error) {
	rel := strings.TrimPrefix(ct.PGData, path.Clean(ct.mountOf(ct.PGData)))
	out, code, err := docker.Exec(ctx, utilID, []string{"sh", "-c", pgVersionScript, "sh", path.Join(vol.UtilPath(), rel)}, nil, nil)
	if err != nil || (code != 0 && code != 3) {
		return false, fmt.Errorf("exit %d: %v %s", code, err, out)
	}
	return code == 0, nil
}

// checkLostData fails the drill for a server that would start with an empty
// database. The server that the dump goes to can do without its data
// directory.
func checkLostData(plan *l4Plan, dumpServer *l4Container, rc *runContext) error {
	for _, ct := range plan.Containers {
		lost, ok := plan.lostData[ct.Name]
		if !ok {
			continue
		}
		if dumpServer != nil && dumpServer.Name == ct.Name {
			if lost.backupPath == "" {
				continue
			}
			rc.evidence.Step("restore", lost.detail+"; the database comes from the dump", lost.backupPath, nil)
			continue
		}
		err := failf(FailSnapshotMissing, "%s, so it would start with an empty database; %s", lost.detail, lost.fix)
		rc.evidence.Step("restore", lost.detail, lost.backupPath, err)
		return err
	}
	return nil
}

// unmappedMounts returns the mounts no confirmed mapping covers. Those of a
// database server with a known data directory tell whether they hold it.
func (p *l4Plan) unmappedMounts() []closure.Mount {
	mounts := slices.Clone(p.unmapped)
	for i, m := range mounts {
		for _, ct := range p.Containers {
			dir, content := ct.MySQLData, closure.ContentMySQL
			if ct.isPostgres() {
				dir, content = ct.pgDataDir(), closure.ContentPostgres
			}
			if ct.Name != m.Container || dir == "" {
				continue
			}
			mounts[i].Content = closure.ContentNoDatabase
			if ct.mountOf(dir) == m.Dest {
				mounts[i].Content = content
			}
		}
	}
	return mounts
}
