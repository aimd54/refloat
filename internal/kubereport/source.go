// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package kubereport

import (
	"context"
	"time"
)

// Source is a system that backs up persistent volumes. It only reads what
// that system records; it opens no backup.
type Source interface {
	Name() string
	// Handles reports whether this source would hold the backups of pv.
	Handles(pv PersistentVolume) bool
	// Backups returns every backup recorded for pv, in any state. No
	// backup is an answer; what could not be read is an error.
	Backups(ctx context.Context, pv PersistentVolume) (VolumeBackups, error)
	// Targets returns the places this source writes backups to.
	Targets(ctx context.Context) ([]Target, error)
}

// VolumeBackups is what a source records about one volume.
type VolumeBackups struct {
	// Target is where new backups of the volume go; "" when not known.
	Target  string
	Backups []Backup
	// Doubts are what the records leave open, for the reader to see.
	Doubts []string
}

// Backup is one backup of one volume. A zero time was not recorded.
type Backup struct {
	Name      string
	Completed bool
	State     string    // the source's own word
	Error     string    // recorded beside the state
	DataTime  time.Time // the moment the data in it was captured
	Created   time.Time // when the source recorded it
	SizeBytes int64     // 0 when not recorded
	Target    string
}

// Target is a place backups are written to.
type Target struct {
	Name         string
	Available    bool
	LastSync     time.Time     // zero: never
	PollInterval time.Duration // zero: the source does not sync on a schedule
}

// newerNotCompleted counts the backups that did not complete and may hold
// newer data than newest, all of them when it is nil, and returns the state
// of the newest. One without any time counts as newer.
func newerNotCompleted(backups []Backup, newest *Backup) *NotCompleted {
	var out NotCompleted
	var last time.Time
	for _, b := range backups {
		at := b.DataTime
		if at.IsZero() {
			at = b.Created
		}
		if b.Completed || (newest != nil && !at.IsZero() && !at.After(newest.DataTime)) {
			continue
		}
		if out.Count == 0 || at.After(last) {
			last, out.NewestState = at, b.State
		}
		out.Count++
	}
	if out.Count == 0 {
		return nil
	}
	return &out
}

// newestCompleted returns the completed backup with the newest data, nil
// for none. A backup without a data time counts as the oldest.
func newestCompleted(backups []Backup) *Backup {
	var newest *Backup
	for i := range backups {
		b := &backups[i]
		if b.Completed && (newest == nil || b.DataTime.After(newest.DataTime)) {
			newest = b
		}
	}
	return newest
}
