package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	m "github.com/pocketbase/pocketbase/migrations"

	"github.com/oldbear24/PocketServerManager/internal/schema"
)

func init() {
	m.Register(upBackupRestores, downBackupRestores)
}

// maxDownload is the largest download of a snapshot: the largest file an
// agent may send the panel.
const maxDownload = 1 << 30

// upBackupRestores adds restores (#30): each restore, dry run and download of
// a snapshot, what it restored where, and a download's file while it is kept.
// Only admins restore, and only admins read them: a download holds the
// snapshot's files.
func upBackupRestores(app core.App) error {
	hosts, err := app.FindCollectionByNameOrId(schema.Hosts)
	if err != nil {
		return err
	}
	targets, err := app.FindCollectionByNameOrId(schema.BackupTargets)
	if err != nil {
		return err
	}
	jobs, err := app.FindCollectionByNameOrId(schema.BackupJobs)
	if err != nil {
		return err
	}
	commands, err := app.FindCollectionByNameOrId(schema.Commands)
	if err != nil {
		return err
	}
	users, err := app.FindCollectionByNameOrId(schema.Users)
	if err != nil {
		return err
	}

	restores := newCollection(schema.BackupRestores, access{list: schema.RuleAdmin, view: schema.RuleAdmin})
	restores.Fields.Add(
		// the repository the snapshot is in
		&core.RelationField{Name: "target", Required: true, CollectionId: targets.Id, MaxSelect: 1, CascadeDelete: true},
		// the job that made the snapshot, while it is there
		&core.RelationField{Name: "job", CollectionId: jobs.Id, MaxSelect: 1},
		&core.TextField{Name: "snapshot_id", Required: true, Max: 64},
		&core.DateField{Name: "snapshot_time"},
		// original, path, volume or download
		&core.SelectField{Name: "kind", Required: true, MaxSelect: 1, Values: []string{
			schema.RestoreOriginal, schema.RestorePath, schema.RestoreVolume, schema.RestoreDownload,
		}},
		// the server whose agent restores, or sends the download
		&core.RelationField{Name: "host", Required: true, CollectionId: hosts.Id, MaxSelect: 1, CascadeDelete: true},
		// what is restored, and where: a list of source, include and
		// volume or path, as the command has them
		&core.JSONField{Name: "parts", MaxSize: 64 << 10},
		// a download's file or directory of the snapshot
		&core.TextField{Name: "source", Max: 4096},
		&core.BoolField{Name: "dry_run"},
		// the admin allowed overwriting destinations that hold files
		&core.BoolField{Name: "overwrite"},
		// the destinations became as the snapshot was: what it does not
		// hold was removed, within what was restored
		&core.BoolField{Name: "delete"},
		&core.SelectField{Name: "status", Required: true, MaxSelect: 1, Values: []string{
			schema.RestoreQueued, schema.RestoreRunning, schema.RestoreSucceeded, schema.RestoreFailed, schema.RestoreCancelled,
		}},
		&core.RelationField{Name: "command", CollectionId: commands.Id, MaxSelect: 1},
		&core.RelationField{Name: "requested_by", CollectionId: users.Id, MaxSelect: 1},
		&core.DateField{Name: "started_at"},
		&core.DateField{Name: "finished_at"},
		// what each part restored, or a dry run would: counts, and the
		// first files it would change; the containers that were stopped
		&core.JSONField{Name: "result", MaxSize: 512 << 10},
		&core.TextField{Name: "error", Max: 4096},
		// the end of the job's output, with its secrets hidden
		&core.TextField{Name: "log", Max: 32 << 10},
		// a download, kept until expires_at
		&core.FileField{Name: "file", MaxSelect: 1, MaxSize: maxDownload, Protected: true},
		&core.NumberField{Name: "size_bytes", OnlyInt: true},
		&core.DateField{Name: "expires_at"},
	)
	restores.AddIndex("idx_backup_restores_created", false, "created", "")
	restores.AddIndex("idx_backup_restores_command", false, "command", "")
	return app.Save(restores)
}

func downBackupRestores(app core.App) error {
	collection, err := app.FindCollectionByNameOrId(schema.BackupRestores)
	if err != nil {
		return err
	}
	return app.Delete(collection)
}
