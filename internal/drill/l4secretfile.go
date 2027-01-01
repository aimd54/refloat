// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/secret"
)

const (
	// maxSecretFile is the largest secret file L4 restores.
	maxSecretFile = 1 << 20
	// minScrubbed is the length under which a secret is too common a word
	// to remove from the evidence.
	minScrubbed = 4
	// minScrubbedLine is the same for one line of a secret of several lines,
	// and for a secret inside a base64 text.
	minScrubbedLine = 8
)

// l4SecretFile is a file that holds a secret one container reads: a *_FILE
// variable points to it, or it is a mount of a file that such a variable of
// another container points to.
type l4SecretFile struct {
	Container string
	Vars      []string // the variables that point to it, none for a shared mount
	Path      string
	Source    string // host path of the file, empty unless it is a mount of its own
	missing   bool   // no backup holds it: the drill puts the placeholder there
}

// label names the file, and the variables that point to it, for people.
func (f *l4SecretFile) label() string {
	if len(f.Vars) == 0 {
		return f.Path
	}
	return fmt.Sprintf("%s (%s)", f.Path, strings.Join(f.Vars, ", "))
}

// findSecretFiles lists the secret files of the stack, by container.
func findSecretFiles(containers []l4Container) []*l4SecretFile {
	var files []*l4SecretFile
	at := func(ct, file string) *l4SecretFile {
		for _, f := range files {
			if f.Container == ct && f.Path == file {
				return f
			}
		}
		f := &l4SecretFile{Container: ct, Path: file}
		files = append(files, f)
		return f
	}
	sources := map[string]bool{}
	for _, ct := range containers {
		for _, kv := range ct.Env {
			name, file, _ := strings.Cut(kv, "=")
			if !secret.IsSecretFileVar(name) || !strings.HasPrefix(file, "/") {
				continue
			}
			file = path.Clean(file)
			f := at(ct.Name, file)
			f.Vars = append(f.Vars, name)
			for _, mnt := range ct.Mounts {
				if mnt.VolKey == "" && path.Clean(mnt.Dest) == file {
					f.Source = mnt.Source
					sources[mnt.Source] = true
				}
			}
		}
	}
	for _, ct := range containers {
		for _, mnt := range ct.Mounts {
			if mnt.VolKey == "" && sources[mnt.Source] {
				at(ct.Name, path.Clean(mnt.Dest)).Source = mnt.Source
			}
		}
	}
	return files
}

// secretFile returns the secret file that is the container's mount at dest,
// nil when that mount is none.
func (p *l4Plan) secretFile(ct, dest string) *l4SecretFile {
	for _, f := range p.secretFiles {
		if f.Container == ct && f.Source != "" && f.Path == path.Clean(dest) {
			return f
		}
	}
	return nil
}

// secretContent is what the backup holds for a file with a mount of its own,
// nil when it holds nothing.
func (p *l4Plan) secretContent(f *l4SecretFile) []byte {
	for dest, name := range p.mounts[f.Container] {
		if vol := p.volume(name); vol != nil && path.Clean(dest) == f.Path {
			return vol.content
		}
	}
	return nil
}

// secretVolume returns the restored volume the container sees at the file's
// path, and the file's path inside it. It returns nil when there is none.
func (p *l4Plan) secretVolume(f *l4SecretFile) (*l4Volume, string) {
	var closest *l4Volume
	at, rel := "", ""
	for dest, name := range p.mounts[f.Container] {
		vol, dest := p.volume(name), path.Clean(dest)
		if vol == nil || vol.dropped || len(dest) <= len(at) {
			continue
		}
		if inside, ok := strings.CutPrefix(f.Path+"/", strings.TrimSuffix(dest, "/")+"/"); ok {
			closest, at, rel = vol, dest, strings.TrimSuffix(inside, "/")
		}
	}
	return closest, rel
}

// markMissingSecretFiles records the files that no backup holds. Those in a
// restored folder are known only once it is restored.
func (p *l4Plan) markMissingSecretFiles() {
	for _, f := range p.secretFiles {
		vol, _ := p.secretVolume(f)
		f.missing = vol == nil && p.secretContent(f) == nil
	}
}

// readSecretFile reads the whole file from the snapshot. It returns nil when
// the snapshot does not hold the file, or holds it empty.
func readSecretFile(ctx context.Context, tool backup.Tool, repo backup.Repo, snapshotID, file string) ([]byte, error) {
	stream, wait, err := tool.DumpStream(ctx, repo, snapshotID, file)
	var content []byte
	if err == nil {
		content, err = io.ReadAll(io.LimitReader(stream, maxSecretFile+1))
		stream.Close()
		if waitErr := wait(); len(content) > maxSecretFile {
			return nil, tooLarge(file)
		} else if err == nil {
			err = waitErr
		}
	}
	switch {
	case errors.Is(err, backup.ErrNotInSnapshot):
		return nil, nil
	case err != nil:
		return nil, err
	case len(bytes.Trim(content, "\x00")) == 0: // an empty folder is dumped as zeros
		return nil, nil
	}
	return content, nil
}

func tooLarge(file string) error {
	return fmt.Errorf("the secret file %s is larger than %s", file, humanBytes(maxSecretFile))
}

// secretArchive packs files, absolute path to content, for CopyTarTo at "/".
// Every user can read them, as Compose secrets.
func secretArchive(files map[string][]byte) ([]byte, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: strings.TrimPrefix(name, "/"), Typeflag: tar.TypeReg, Mode: 0o444, Size: int64(len(content))}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(content); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// fileContent is what the drill writes for a file it has to put in place.
func (p *l4Plan) fileContent(f *l4SecretFile) []byte {
	if content := p.secretContent(f); content != nil {
		return content
	}
	return []byte(l4Placeholder)
}

// placeSecretFiles decides, before any container of the stack starts, where
// each secret file comes from. It completes the restored volumes with the
// files they lack, in the drill's copy. The files outside a volume are left
// to copySecretFiles.
func (p *l4Plan) placeSecretFiles(ctx context.Context, docker *DockerRunner, base, network string, rc *runContext) error {
	for _, f := range p.secretFiles {
		if content := p.secretContent(f); content != nil {
			addSecretText(rc, string(content))
		}
	}
	placed := map[string]string{} // place in a volume -> what the drill wrote
	for _, ct := range p.Containers {
		var inVolume []*l4SecretFile
		for _, f := range p.secretFiles {
			if f.Container != ct.Name {
				continue
			}
			if vol, _ := p.secretVolume(f); vol != nil {
				inVolume = append(inVolume, f)
				continue
			}
			f.missing = p.secretContent(f) == nil
			recordSecretFile(rc, f, "restored from the backup")
		}
		if len(inVolume) == 0 {
			continue
		}
		if err := p.placeInVolumes(ctx, docker, ct, inVolume, placed, base, network, rc); err != nil {
			return err
		}
	}
	return nil
}

func recordSecretFile(rc *runContext, f *l4SecretFile, origin string) {
	detail := fmt.Sprintf("%s: %s %s", f.Container, f.label(), origin)
	if f.missing {
		detail = fmt.Sprintf("%s: no backup holds %s; the drill puts a placeholder there", f.Container, f.label())
	}
	rc.evidence.Step("secret-file", detail, "", nil)
}

// placeInVolumes handles the files that ct sees inside restored volumes. It
// looks at them through a container like ct that never starts, so that links
// lead where they do for ct.
func (p *l4Plan) placeInVolumes(ctx context.Context, docker *DockerRunner, ct l4Container, files []*l4SecretFile, placed map[string]string, base, network string, rc *runContext) error {
	spec := ct.spec(base, network, p)
	spec.Name = base + "-files-" + sanitizeName(ct.Name)
	for i := range spec.Mounts {
		spec.Mounts[i].RO = false
	}
	view, err := docker.CreateContainer(ctx, spec)
	if err != nil {
		return failf(FailStart, "create a container to read the secret files of %s: %v", ct.Name, err)
	}
	defer cleanup(func(c context.Context) error { return docker.RemoveContainer(c, view) })
	// A link in a folder can lead to one of them.
	if err := p.copySecretFiles(ctx, docker, view, ct.Name); err != nil {
		return failf(FailRestore, "put the secret files of %s in place: %v", ct.Name, err)
	}
	for _, f := range files {
		vol, rel := p.secretVolume(f)
		if rel == "" {
			return failf(FailRestore, "%s: %s is a folder in the backup, not a file", ct.Name, f.label())
		}
		place := path.Join(vol.Name, rel)
		ours := placed[place]
		found, err := docker.readFile(ctx, view, f.Path)
		if err != nil {
			return failf(FailRestore, "read %s of %s in the restored folder: %v", f.label(), ct.Name, err)
		}
		if string(found) != l4Placeholder {
			addSecretText(rc, string(found))
		}
		if f.Source == "" && found != nil {
			if ours != "" && ours != l4Placeholder {
				return p.sharedPlace(f, vol)
			}
			f.missing = string(found) == l4Placeholder
			recordSecretFile(rc, f, "comes from the restored folder")
			continue
		}
		f.missing = p.secretContent(f) == nil
		content := p.fileContent(f)
		switch {
		case string(found) == string(content):
		case ours != "", found != nil && p.othersRead(vol.Name, place):
			return p.sharedPlace(f, vol)
		default:
			if err := docker.copyFiles(ctx, view, map[string][]byte{f.Path: content}); err != nil {
				return failf(FailRestore, "put %s of %s in place: %v", f.label(), ct.Name, err)
			}
			placed[place] = string(content)
		}
		recordSecretFile(rc, f, "restored from the backup")
	}
	return nil
}

// othersRead reports whether a container sees the volume's own file at place,
// without a file of its own mounted over it.
func (p *l4Plan) othersRead(volume, place string) bool {
	covered := map[string]bool{}
	for _, f := range p.secretFiles {
		if vol, rel := p.secretVolume(f); vol != nil && f.Source != "" && path.Join(vol.Name, rel) == place {
			covered[f.Container] = true
		}
	}
	for ct, mounts := range p.mounts {
		for _, v := range mounts {
			if v == volume && !covered[ct] {
				return true
			}
		}
	}
	return false
}

// sharedPlace is the failure of a file that one container mounts over a
// folder, where another container finds a different file.
func (p *l4Plan) sharedPlace(f *l4SecretFile, vol *l4Volume) error {
	return failf(FailRestore, "%s: %s is in the folder %s, which several containers share and where they see different files. "+
		"The drill cannot rebuild that: mount the secret outside the folder", f.Container, f.label(), vol.DumpPath)
}

// copySecretFiles puts the secret files that no restored volume holds in a
// container that has not started.
func (p *l4Plan) copySecretFiles(ctx context.Context, docker *DockerRunner, ctID, name string) error {
	files := map[string][]byte{}
	for _, f := range p.secretFiles {
		if vol, _ := p.secretVolume(f); vol == nil && f.Container == name {
			files[f.Path] = p.fileContent(f)
		}
	}
	if len(files) == 0 {
		return nil
	}
	return docker.copyFiles(ctx, ctID, files)
}

// copyFiles writes files, absolute path to content, into a container. A file
// replaces a link or an empty folder of that name.
func (r *DockerRunner) copyFiles(ctx context.Context, containerID string, files map[string][]byte) error {
	archive, err := secretArchive(files)
	if err != nil {
		return err
	}
	_, err = r.cli.CopyToContainer(ctx, containerID, client.CopyToContainerOptions{
		DestinationPath: "/", Content: bytes.NewReader(archive), CopyUIDGID: true, AllowOverwriteDirWithFile: true,
	})
	return r.explain(err)
}

// readFile returns the content of a file as the container sees it, links
// followed. It returns nil when there is no regular file or an empty one,
// and an error for a folder that holds something.
func (r *DockerRunner) readFile(ctx context.Context, containerID, file string) ([]byte, error) {
	at := file
	res, err := r.cli.ContainerStatPath(ctx, containerID, client.ContainerStatPathOptions{Path: at})
	if err == nil && res.Stat.Mode&os.ModeSymlink != 0 {
		at = res.Stat.LinkTarget
		res, err = r.cli.ContainerStatPath(ctx, containerID, client.ContainerStatPathOptions{Path: at})
	}
	switch {
	case errdefs.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, r.explain(err)
	case !res.Stat.Mode.IsDir() && (!res.Stat.Mode.IsRegular() || res.Stat.Size == 0):
		return nil, nil
	case res.Stat.Mode.IsRegular() && res.Stat.Size > maxSecretFile:
		return nil, tooLarge(file)
	}
	copied, err := r.cli.CopyFromContainer(ctx, containerID, client.CopyFromContainerOptions{SourcePath: at})
	if err != nil {
		return nil, r.explain(err)
	}
	defer copied.Content.Close()
	tr := tar.NewReader(copied.Content)
	hdr, err := tr.Next()
	if err != nil {
		return nil, err
	}
	if hdr.Typeflag == tar.TypeDir {
		if _, err := tr.Next(); err == io.EOF {
			return nil, nil
		}
		return nil, fmt.Errorf("it is a folder, not a file")
	}
	return io.ReadAll(io.LimitReader(tr, maxSecretFile))
}

// addSecretText keeps a secret that a file holds out of the evidence: the
// whole text and each of its lines, in the forms a program may print.
func addSecretText(rc *runContext, content string) {
	var forms []string
	if whole := strings.TrimSpace(content); len(whole) >= minScrubbed {
		forms = append(secret.Forms(whole, minScrubbed), secret.Base64Forms(whole, minScrubbedLine)...)
	}
	for line := range strings.Lines(content) {
		if line = strings.TrimSpace(line); len(line) >= minScrubbedLine {
			forms = append(forms, secret.Forms(line, minScrubbedLine)...)
		}
	}
	rc.evidence.AddSecrets(forms)
}
