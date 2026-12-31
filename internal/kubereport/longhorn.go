// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package kubereport

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/aimd54/refloat/internal/kube"
)

// Names from longhorn-manager v1.12: types/types.go for the driver and the
// labels, k8s/pkg/apis/longhorn/v1beta2 for the resources and their fields.
const (
	longhornDriver      = "driver.longhorn.io"
	longhornVolumeLabel = "backup-volume"
	longhornTargetLabel = "backup-target"
	longhornCompleted   = "Completed"
)

var (
	longhornBackups = kube.Resource{Group: "longhorn.io", Version: "v1beta2", Plural: "backups"}
	longhornTargets = kube.Resource{Group: "longhorn.io", Version: "v1beta2", Plural: "backuptargets"}
	longhornVolumes = kube.Resource{Group: "longhorn.io", Version: "v1beta2", Plural: "volumes"}
)

type longhornBackup struct {
	Metadata objectMeta `json:"metadata"`
	Status   struct {
		State             string `json:"state"`
		Error             string `json:"error"`
		VolumeName        string `json:"volumeName"`
		SnapshotCreatedAt string `json:"snapshotCreatedAt"`
		Size              string `json:"size"`
		BackupTargetName  string `json:"backupTargetName"`
	} `json:"status"`
}

type longhornTarget struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		PollInterval string `json:"pollInterval"`
	} `json:"spec"`
	Status struct {
		Available    bool       `json:"available"`
		LastSyncedAt *time.Time `json:"lastSyncedAt"`
	} `json:"status"`
}

type longhornVolume struct {
	Spec struct {
		BackupTargetName string `json:"backupTargetName"`
	} `json:"spec"`
}

// longhorn reads the backups Longhorn records in its own namespace.
type longhorn struct {
	client    *kube.Client
	namespace string
}

func (l longhorn) Name() string { return "longhorn" }

func (l longhorn) Handles(pv PersistentVolume) bool {
	return pv.Spec.CSI != nil && pv.Spec.CSI.Driver == longhornDriver
}

func (l longhorn) Backups(ctx context.Context, pv PersistentVolume) (VolumeBackups, error) {
	name := pv.Spec.CSI.VolumeHandle
	if name == "" {
		return VolumeBackups{}, errors.New("the persistent volume names no Longhorn volume")
	}
	volume, err := kube.Get[longhornVolume](ctx, l.client, longhornVolumes, l.namespace, name)
	missing := kube.IsNotFound(err)
	if err != nil && !missing {
		return VolumeBackups{}, &readError{longhornVolumes, l.namespace, err}
	}
	items, err := kube.List[longhornBackup](ctx, l.client, longhornBackups, l.namespace, longhornVolumeLabel+"="+name)
	if err != nil {
		return VolumeBackups{}, &readError{longhornBackups, l.namespace, err}
	}
	out := VolumeBackups{Target: volume.Spec.BackupTargetName}
	others := 0
	for _, item := range items {
		// The volume's name in the status is empty until the backup has
		// been read back from the target.
		inStatus := item.Status.VolumeName
		if item.Metadata.Labels[longhornVolumeLabel] != name || (inStatus != "" && inStatus != name) {
			others++
			continue
		}
		out.Backups = append(out.Backups, item.backup())
	}
	if missing && len(out.Backups) == 0 {
		// Another namespace answers with an empty list, not an error.
		return VolumeBackups{}, fmt.Errorf("namespace %s holds neither the Longhorn volume nor a backup of it; is Longhorn installed there?", l.namespace)
	}
	if missing {
		out.Doubts = append(out.Doubts, "Longhorn has backups of this volume and no longer has the volume")
	}
	switch {
	case others == 1:
		out.Doubts = append(out.Doubts, "1 backup record names another volume and is not counted")
	case others > 1:
		out.Doubts = append(out.Doubts, fmt.Sprintf("%d backup records name another volume and are not counted", others))
	}
	return out, nil
}

// backup keeps a target only when the label and the status agree on it, or
// one of them is empty. Completed can come with an error: the controller
// sets the state when it finds the backup on the target, and leaves the
// error of an earlier attempt.
func (b longhornBackup) backup() Backup {
	out := Backup{
		Name:      b.Metadata.Name,
		State:     cmp.Or(b.Status.State, "New"),
		Error:     b.Status.Error,
		Completed: b.Status.State == longhornCompleted && b.Metadata.DeletionTimestamp == nil,
		Target:    cmp.Or(b.Status.BackupTargetName, b.Metadata.Labels[longhornTargetLabel]),
	}
	if label := b.Metadata.Labels[longhornTargetLabel]; label != "" && label != out.Target {
		out.Target = ""
	}
	if b.Metadata.DeletionTimestamp != nil {
		out.State = "Deleting"
	}
	if b.Metadata.CreationTimestamp != nil {
		out.Created = *b.Metadata.CreationTimestamp
	}
	out.DataTime, _ = time.Parse(time.RFC3339, b.Status.SnapshotCreatedAt)
	if size, err := strconv.ParseInt(b.Status.Size, 10, 64); err == nil && size > 0 {
		out.SizeBytes = size
	}
	return out
}

func (l longhorn) Targets(ctx context.Context) ([]Target, error) {
	items, err := kube.List[longhornTarget](ctx, l.client, longhornTargets, l.namespace, "")
	if err != nil {
		return nil, &readError{longhornTargets, l.namespace, err}
	}
	var out []Target
	for _, item := range items {
		t := Target{Name: item.Metadata.Name, Available: item.Status.Available}
		if item.Status.LastSyncedAt != nil {
			t.LastSync = *item.Status.LastSyncedAt
		}
		if item.Spec.PollInterval != "" {
			t.PollInterval, err = time.ParseDuration(item.Spec.PollInterval)
			if err != nil {
				return nil, fmt.Errorf("backup target %s: the poll interval is not a duration", t.Name)
			}
		}
		out = append(out, t)
	}
	return out, nil
}
