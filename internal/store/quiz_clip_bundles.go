package store

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"devkeeper.com/quiz/internal/domain"
)

// ClipRange связывает вопрос с байтовым диапазоном в общем MP3.
type ClipRange struct {
	QuestionID uuid.UUID `json:"question_id"`
	ByteOffset int64     `json:"byte_offset"`
	ByteSize   int64     `json:"byte_size"`
}

// PendingQuizClips возвращает клипы, которые ещё предстоит опубликовать.
func (r PackRepository) PendingQuizClips(ctx context.Context, packID uuid.UUID) ([]domain.Question, error) {
	return query[domain.Question](ctx, r.db, `SELECT q.* FROM quiz_questions q JOIN quiz_rounds r ON r.id=q.round_id
		WHERE r.pack_id=$1 AND NOT q.deleted AND q.status<>'ready' ORDER BY q.number,q.id`, []any{packID})
}

// RenewQuizClip продлевает захват пакета на время очередного этапа сборки.
func (u *UnitOfWork) RenewQuizClip(ctx context.Context, task QuizClipTask, seconds int) (*time.Time, error) {
	row, err := one[struct{ ClipLeaseUntil *time.Time }](ctx, u.db, `UPDATE quiz_questions
		SET clip_lease_until=clock_timestamp()+make_interval(secs => $3::int)
		WHERE id=$1 AND status='pending' AND clip_lease_until=$2 AND clip_lease_until>clock_timestamp()
		RETURNING clip_lease_until`, []any{task.Question.ID, task.Question.ClipLeaseUntil, seconds})

	return row.ClipLeaseUntil, err
}

// FinishQuizBundle публикует диапазоны и готовность всех включённых вопросов одной транзакцией.
func (u *UnitOfWork) FinishQuizBundle(ctx context.Context, task QuizClipTask, name string, clips []ClipRange) error {
	return u.transaction(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx *UnitOfWork) error {
		if _, err := one[struct{ ID uuid.UUID }](ctx, tx.db, "SELECT id FROM quiz_packs WHERE id=$1 FOR UPDATE",
			[]any{task.PackID}); err != nil {
			return err
		}

		if _, err := one[struct{ ID uuid.UUID }](ctx, tx.db, `SELECT id FROM quiz_questions
			WHERE id=$1 AND status='pending' AND clip_lease_until=$2 AND clip_lease_until>clock_timestamp() FOR UPDATE`,
			[]any{task.Question.ID, task.Question.ClipLeaseUntil}); err != nil {
			return err
		}

		if err := execute(ctx, tx.db, `WITH chunks AS (
			SELECT * FROM jsonb_to_recordset($3::jsonb) AS c(question_id uuid,byte_offset bigint,byte_size bigint)
		), saved AS (
			UPDATE quiz_questions q SET status='ready',clip_name=q.id::text || '.mp3',
				clip_lease_until=NULL,clip_error=''
			FROM chunks c,quiz_rounds r WHERE q.id=c.question_id AND q.round_id=r.id
				AND r.pack_id=$1 AND NOT q.deleted AND q.status<>'ready'
			RETURNING q.id
		) INSERT INTO quiz_clip_ranges(question_id,bundle_name,byte_offset,byte_size)
		SELECT s.id,$2,c.byte_offset,c.byte_size FROM saved s JOIN chunks c ON c.question_id=s.id`,
			[]any{task.PackID, name, clips}); err != nil {
			return err
		}

		return tx.Packs.updateClipStatus(ctx, task.PackID, "")
	})
}

// AudioClip возвращает источник готового клипа по сквозному номеру вопроса.
func (r PackRepository) AudioClip(ctx context.Context, packID uuid.UUID, number int, readyOnly bool) (domain.ClipSource, error) {
	return one[domain.ClipSource](ctx, r.db, `SELECT q.clip_name,COALESCE(c.bundle_name,'') AS bundle_name,
		COALESCE(c.byte_offset,0) AS byte_offset,COALESCE(c.byte_size,0) AS byte_size
		FROM quiz_questions q JOIN quiz_rounds r ON r.id=q.round_id JOIN quiz_pack_status p ON p.id=r.pack_id
		LEFT JOIN quiz_clip_ranges c ON c.question_id=q.id
		WHERE p.id=$1 AND q.number=$2 AND NOT q.deleted AND q.status='ready' AND q.clip_name<>''
		AND (NOT $3::boolean OR p.status='ready')`, []any{packID, number, readyOnly})
}

const usedClipBundles = `SELECT c.bundle_name
		FROM quiz_clip_ranges c JOIN quiz_questions q ON q.id=c.question_id WHERE NOT q.deleted
		UNION SELECT snapshot->>'bundle_name' FROM question_feedback
		WHERE type<>'like' AND snapshot->>'bundle_name'<>''`

// UsedClipBundles возвращает имена общих MP3, используемых вопросами или снимками жалоб.
func (u *UnitOfWork) UsedClipBundles(ctx context.Context) ([]struct{ BundleName string }, error) {
	return query[struct{ BundleName string }](ctx, u.db, usedClipBundles, nil)
}

// ClipBundleInUse проверяет, можно ли удалить общий MP3 из S3.
func (u *UnitOfWork) ClipBundleInUse(ctx context.Context, name string) (bool, error) {
	var used bool

	err := u.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM (`+usedClipBundles+`) used WHERE bundle_name=$1)`,
		name).Scan(&used)

	return used, translate(err)
}
