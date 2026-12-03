package operator

import (
	"context"
	"database/sql"
	"encoding/json"
)

func (s *annotationService) persistTagJob(job *tagJob, targets []string, op json.RawMessage, titles map[string]string) error {
	return persistTagJobIn(s.rt.ctx, s.rt.annotationReads().db, job, targets, op, titles)
}

// persistTagJobIn is persistTagJob on q, a transaction or the database.
func persistTagJobIn(ctx context.Context, q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, job *tagJob, targets []string, op json.RawMessage, titles map[string]string) error {
	data, _ := json.Marshal(job)
	names, _ := json.Marshal(targets)
	labels, _ := json.Marshal(titles)
	_, err := q.ExecContext(ctx, `INSERT INTO annotation_tag_job(caller,job_json,targets,op,titles) VALUES(?,?,?,?,?) ON CONFLICT(caller) DO UPDATE SET job_json=excluded.job_json,targets=excluded.targets,op=excluded.op,titles=excluded.titles`, job.Actor, data, names, []byte(op), labels)
	return err
}

// dropRetiredTitles takes out of titles every meeting that retention is
// retiring or has retired. The titles are captured before the job is saved,
// and retention may scrub a meeting in between; a save that wrote them as
// captured would put the scrubbed title back. Called inside the transaction
// that saves the job, which holds the annotations write lock from its start:
// a retention scrub that committed earlier marked the meeting retired in the
// job database before it began, so this read sees it, and a scrub that runs
// later finds the saved row and scrubs it. Either way no retired title stays
// saved, and the job runs with the same titles it saved.
func (s *annotationService) dropRetiredTitles(ctx context.Context, titles map[string]string) error {
	if s.rt.store == nil || len(titles) == 0 {
		return nil
	}
	names := make([]string, 0, len(titles))
	for name := range titles {
		names = append(names, name)
	}
	retired, err := s.rt.store.retiredAmong(ctx, names)
	if err != nil {
		return err
	}
	for name := range titles {
		if retired[meetingStem(name)] {
			delete(titles, name)
		}
	}
	return nil
}

// retiredAmong is the stems of the given meetings that retention is retiring
// or has retired. A meeting's lifecycle row may be named for its .opus or its
// .json file, so both are looked up. Only these names are read: the save that
// calls it holds the annotations write lock, and the lifecycle table keeps
// every meeting ever retired.
func (s *Store) retiredAmong(ctx context.Context, names []string) (map[string]bool, error) {
	candidates := make([]string, 0, 2*len(names))
	for _, name := range names {
		stem := meetingStem(name)
		candidates = append(candidates, stem+".opus", stem+".json")
	}
	encoded, err := json.Marshal(candidates)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM meeting_lifecycle WHERE name IN (SELECT value FROM json_each(?)) AND state IN ('retiring','retired')`, string(encoded))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	retired := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		retired[meetingStem(name)] = true
	}
	return retired, rows.Err()
}

func (s *annotationService) updateTagJob(job *tagJob) error {
	data, err := json.Marshal(s.jobs.snapshot(job.Actor))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.rt.ctx), annotateIndexTimeout)
	defer cancel()
	_, err = s.rt.annotationReads().db.ExecContext(ctx, `UPDATE annotation_tag_job SET job_json=? WHERE caller=? AND json_extract(job_json,'$.id')=?`, data, job.Actor, job.ID)
	return err
}
func (s *annotationService) restoreTagJobs() {
	store := s.rt.annotationReads()
	if store == nil || s.rt.ctx == nil {
		return
	}
	rows, err := store.db.QueryContext(s.rt.ctx, `SELECT job_json,targets,op,titles FROM annotation_tag_job`)
	if err != nil {
		s.logf("annotations: restore jobs: %v", err)
		return
	}
	type saved struct {
		job     tagJob
		targets []string
		op      json.RawMessage
		titles  map[string]string
	}
	var jobs []saved
	for rows.Next() {
		var data, names, labels []byte
		var item saved
		if err = rows.Scan(&data, &names, &item.op, &labels); err != nil {
			break
		}
		if err = json.Unmarshal(data, &item.job); err != nil {
			break
		}
		if err = json.Unmarshal(names, &item.targets); err != nil {
			break
		}
		if err = json.Unmarshal(labels, &item.titles); err != nil {
			break
		}
		jobs = append(jobs, item)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		s.logf("annotations: restore jobs: %v", err)
		return
	}
	for _, item := range jobs {
		item := item
		resume := item.job.State == tagJobRunning || item.job.State == tagJobInterrupted
		if resume {
			item.job.State = tagJobRunning
		}
		if s.jobs.start(&item.job) && resume {
			s.background(func() { s.runTagJob(&item.job, item.targets, item.op, item.titles) })
		}
	}
}
