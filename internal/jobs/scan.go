package jobs

import "database/sql"

const jobCols = `job_id,job_type,priority,status,IFNULL(idempotency_key,''),payload_json,
	progress_total,progress_done,attempts,max_attempts,cancel_requested,
	IFNULL(error_message,''),created_at,updated_at,IFNULL(started_at,0),IFNULL(completed_at,0)`

const itemCols = `item_id,job_id,item_key,IFNULL(source_path,''),stage,status,attempts,
	IFNULL(checkpoint_json,x''),IFNULL(worker_id,''),IFNULL(lease_until,0),IFNULL(error_message,''),
	created_at,updated_at`

func scanJob(row *sql.Row) (*Job, error) {
	j, err := scanJobRows(row)
	if err != nil {
		return nil, err
	}
	return j, nil
}

type rowScanner interface{ Scan(dest ...any) error }

func scanJobRows(row rowScanner) (*Job, error) {
	var j Job
	var cancel int
	err := row.Scan(&j.ID, &j.Type, &j.Priority, &j.Status, &j.IdempotencyKey, &j.Payload,
		&j.ProgressTotal, &j.ProgressDone, &j.Attempts, &j.MaxAttempts, &cancel,
		&j.ErrorMessage, &j.CreatedAt, &j.UpdatedAt, &j.StartedAt, &j.CompletedAt)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	j.CancelRequested = cancel != 0
	return &j, nil
}

func scanItem(row *sql.Row) (*Item, error) {
	return scanItemRows(row)
}

func scanItemRows(row rowScanner) (*Item, error) {
	var it Item
	err := row.Scan(&it.ID, &it.JobID, &it.Key, &it.SourcePath, &it.Stage, &it.Status,
		&it.Attempts, &it.Checkpoint, &it.WorkerID, &it.LeaseUntil, &it.ErrorMessage,
		&it.CreatedAt, &it.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &it, nil
}
