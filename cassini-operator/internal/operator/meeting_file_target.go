package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
)

// Where a meeting's file is now (#475). The ledger records the path a
// meeting's file had when Cassini last saw it, but people can rename or move
// the file in Files at any time: a path is only a hint, the Nextcloud file id
// is the meeting's file.

// errMeetingFileGone is a meeting whose recorded file is neither at its path
// nor anywhere else in the archive: someone deleted or moved it out.
var errMeetingFileGone = errors.New("the meeting's file is no longer in the archive")

// currentMeetingPath answers where a meeting's recorded file is now: its
// recorded path when the file there is still the same one, or else wherever
// a fresh archive listing finds its file id, which the ledger then records.
func (c ExAppConfig) currentMeetingPath(ctx context.Context, client *http.Client, row meetingLifecycle) (string, error) {
	state, err := c.davPropfindLeafState(ctx, client, ncRecordingsOwner, row.Path)
	if err != nil {
		return "", fmt.Errorf("inspect %s: %w", row.Path, err)
	}
	if state.Exists && state.FileID == row.FileID {
		return row.Path, nil
	}
	c.forgetOwnerListing()
	names, err := c.ownerRecordingNames(ctx, client)
	if err != nil {
		return "", fmt.Errorf("list the archive to find file %d: %w", row.FileID, err)
	}
	name, ok := names[row.FileID]
	if !ok {
		return "", fmt.Errorf("%w: file %d was at %s", errMeetingFileGone, row.FileID, row.Path)
	}
	now := ncRecordingsRoot + "/meetings/" + name
	if c.lifecycle != nil {
		if err := c.lifecycle.moveMeetingLifecyclePath(ctx, row.Name, row.FileID, row.Path, now); err != nil {
			return "", fmt.Errorf("record that meeting %s moved to %s: %w", row.Name, now, err)
		}
	}
	return now, nil
}

// ownerMeetingFileNow is ownerMeetingFile for a caller about to read, write
// or share the file: a meeting the ledger tracks is looked up where its file
// is now, by Nextcloud id, since people can rename it in Files at any time.
// A file found nowhere answers its recorded path, so the caller meets it as
// missing, as before. Without a ledger row it is ownerMeetingFile.
func (c ExAppConfig) ownerMeetingFileNow(ctx context.Context, client *http.Client, meetingID string) (string, error) {
	if c.lifecycle == nil || !validMeetingID(meetingID) {
		return c.ownerMeetingFile(ctx, meetingID)
	}
	row, ok, err := c.lifecycle.meetingLifecycle(ctx, meetingID)
	if err != nil {
		return "", err
	}
	if !ok || row.FileID <= 0 || row.Path == "" {
		return c.ownerMeetingFile(ctx, meetingID)
	}
	if row.State == "retiring" || row.State == "retired" {
		return "", errMeetingRetired
	}
	now, err := c.currentMeetingPath(ctx, client, row)
	if errors.Is(err, errMeetingFileGone) {
		log.Printf("archive: meeting %s: %v", meetingID, err)
		return row.Path, nil
	}
	return now, err
}

// deliveryTarget is where a delivery of a meeting goes. replaces is set when
// the delivery makes a new file for a meeting the ledger already tracks under
// another one: a re-run sealed in the other format, or a meeting whose file
// was deleted from the archive.
type deliveryTarget struct {
	remote   string
	replaces *meetingLifecycle
}

// meetingDeliveryTarget chooses where a delivery of a meeting goes: back over
// its own file, wherever that is now, when the ledger tracks one in this
// format; a new readable name otherwise.
func (rt *Runtime) meetingDeliveryTarget(ctx context.Context, cfg ExAppConfig, client *http.Client, entry json.RawMessage, ref meetingRef, ours func(contentID, jobID string) bool) (deliveryTarget, error) {
	row, ok, err := rt.store.meetingLifecycleByID(ctx, ref.ID)
	if err != nil {
		return deliveryTarget{}, err
	}
	if !ok || row.State != "active" || row.Path == "" || row.FileID <= 0 {
		remote, err := cfg.firstDeliveryRemote(ctx, client, entry, ref, ours)
		return deliveryTarget{remote: remote}, err
	}
	if row.Format == ref.Format {
		remote, err := cfg.currentMeetingPath(ctx, client, row)
		if err == nil {
			return deliveryTarget{remote: remote}, nil
		}
		if !errors.Is(err, errMeetingFileGone) {
			return deliveryTarget{}, err
		}
		log.Printf("delivery: meeting %s: %v; delivering it as a new file", ref.ID, err)
	}
	remote, err := cfg.firstDeliveryRemote(ctx, client, entry, ref, ours)
	if err != nil {
		return deliveryTarget{}, err
	}
	return deliveryTarget{remote: remote, replaces: &row}, nil
}

// replaceMeetingFile makes the file a delivery just verified at remote the
// meeting's file in the ledger. A file of the other format it replaces is
// deleted first, as a re-run in the same format writes over its file: left,
// it would stay shared after retention retired the meeting. An error leaves
// the ledger as it was, so a retry finds the delivered file again (it is the
// meeting's own) and finishes.
func (rt *Runtime) replaceMeetingFile(ctx context.Context, cfg ExAppConfig, client *http.Client, old meetingLifecycle, ref meetingRef, fileID int64, remote string) error {
	if old.FileID == fileID {
		return nil
	}
	if old.Format != ref.Format {
		stale, err := cfg.currentMeetingPath(ctx, client, old)
		switch {
		case errors.Is(err, errMeetingFileGone):
		case err != nil:
			return err
		default:
			if err := cfg.davDeleteUserFile(ctx, client, ncRecordingsOwner, stale); err != nil {
				return fmt.Errorf("delete %s, which the re-run in %s replaces: %w", stale, ref.Format, err)
			}
			log.Printf("delivery: meeting %s: deleted %s, replaced by %s", ref.ID, stale, remote)
		}
	}
	if err := rt.store.retargetMeetingLifecycle(ctx, ref.ID, old.FileID, fileID, remote, ref.Format); err != nil {
		return fmt.Errorf("record %s as meeting %s's file: %w", remote, ref.ID, err)
	}
	cfg.forgetOwnerListing()
	return nil
}
