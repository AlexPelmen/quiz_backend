package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"devkeeper.com/quiz/internal/domain"
)

// AnalysisSettings читает сохранённые правила или исходную таблицу.
func (u *UnitOfWork) AnalysisSettings(ctx context.Context) (domain.AnalysisSettings, error) {
	var settings domain.AnalysisSettings
	err := u.db.QueryRow(ctx, "SELECT value FROM catalog_analysis_settings WHERE id=true").Scan(&settings)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.DefaultAnalysisSettings(), nil
	}
	return settings, translate(err)
}

// SaveAnalysisSettings заменяет таблицы анализа.
func (u *UnitOfWork) SaveAnalysisSettings(ctx context.Context, settings domain.AnalysisSettings) error {
	_, err := u.db.Exec(ctx, `INSERT INTO catalog_analysis_settings(id,value) VALUES(true,$1)
        ON CONFLICT(id) DO UPDATE SET value=excluded.value`, settings)
	return translate(err)
}

// AnalysisRuns возвращает запуски анализа от новых к старым.
func (r RunRepository) AnalysisRuns(ctx context.Context, limit int) ([]domain.ParseRun, error) {
	return query[domain.ParseRun](ctx, r.db, `SELECT * FROM parse_runs WHERE provider=$1
        ORDER BY created_at DESC,id LIMIT $2`, []any{domain.AnalysisProvider, limit})
}

// AnalyzeCatalog пересчитывает цели и статусы и завершает запуск одной транзакцией.
func (u *UnitOfWork) AnalyzeCatalog(ctx context.Context, run domain.ParseRun) error {
	return u.transaction(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx *UnitOfWork) error {
		var active bool
		if err := tx.db.QueryRow(ctx, `SELECT true FROM parse_runs WHERE id=$1 AND status='running'
            AND lease_until=$2 FOR UPDATE`, run.ID, run.LeaseUntil).Scan(&active); err != nil {
			return translate(err)
		}
		settings, err := tx.AnalysisSettings(ctx)
		if err != nil {
			return err
		}
		err = tx.db.QueryRow(ctx, `WITH rules AS MATERIALIZED (
            SELECT t.name, rule.value->'rows' AS rows, rule.priority
            FROM jsonb_array_elements($1::jsonb->'tags') WITH ORDINALITY AS rule(value,priority)
            JOIN tags t ON t.id=(rule.value->>'tag_id')::uuid
        ), desired AS MATERIALIZED (
            SELECT a.id, target.tracks, target.albums,
                (a.target_tracks_num,a.target_albums_num) IS DISTINCT FROM (target.tracks,target.albums) AS changed
            FROM artists a
            LEFT JOIN LATERAL (
                SELECT r.rows FROM rules r WHERE r.name=ANY(a.tags) ORDER BY r.priority LIMIT 1
            ) chosen ON true
            CROSS JOIN LATERAL (
                SELECT threshold.tracks,threshold.albums FROM jsonb_to_recordset(COALESCE(chosen.rows,$1::jsonb->'default'))
                    AS threshold(subscribers bigint,tracks integer,albums integer)
                WHERE threshold.subscribers<=a.yt_subs ORDER BY threshold.subscribers DESC LIMIT 1
            ) target
        ), changed AS (
            UPDATE artists a SET target_tracks_num=d.tracks,target_albums_num=d.albums,updated_at=now()
            FROM desired d WHERE a.id=d.id AND d.changed RETURNING a.id
        )
        SELECT (SELECT count(*) FROM desired),(SELECT count(*) FROM changed)`, settings).Scan(&run.Processed, &run.Fields)
		if err != nil {
			return translate(err)
		}
		if _, err := tx.db.Exec(ctx, `UPDATE artists a SET status=desired.status,updated_at=now()
            FROM (
                SELECT ca.id,CASE WHEN ca.tracks<ca.target_tracks_num OR ca.albums<ca.target_albums_num
                    OR cardinality(ca.missing_fields)>0 THEN 'partial' ELSE 'parsed' END AS status
                FROM catalog_artists ca WHERE ca.status IN ('parsed','partial')
                    AND NOT ca.excluded_from_quiz AND ca.yt_subs IS NOT NULL
            ) desired WHERE a.id=desired.id AND a.status IN ('parsed','partial') AND a.status<>desired.status`); err != nil {
			return translate(err)
		}
		run.Status = "finished"
		return tx.Runs.Finish(ctx, run)
	})
}

// FailAnalysis завершает попытку анализа, если её захват ещё не перешёл другому работнику.
func (r RunRepository) FailAnalysis(ctx context.Context, run domain.ParseRun, cause error) error {
	_, err := r.db.Exec(ctx, `UPDATE parse_runs SET status='errored',error=$3,lease_until=NULL,updated_at=now()
        WHERE id=$1 AND status='running' AND lease_until=$2`, run.ID, run.LeaseUntil, cause.Error())
	return translate(err)
}

// SetInitialTargets заполняет только отсутствующие цели у обрабатываемой карточки.
func (r ArtistRepository) SetInitialTargets(ctx context.Context, artist domain.Artist, tracks, albums int) error {
	return execute(ctx, r.db, `UPDATE artists SET target_tracks_num=COALESCE(target_tracks_num,$2),
        target_albums_num=COALESCE(target_albums_num,$3) WHERE id=$1 AND status='processing'`,
		[]any{artist.ID, tracks, albums})
}
