package store

import (
	"context"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
)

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
