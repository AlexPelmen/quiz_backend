package store

import (
	"context"
	"fmt"

	"devkeeper.com/quiz/internal/domain"
)

// AnalysisPopularity выбирает равномерно распределённые позиции рейтинга с заданным смещением.
func (u *UnitOfWork) AnalysisPopularity(
	ctx context.Context, filter domain.PopularityFilter,
) (domain.PopularitySample, error) {
	var source string

	switch filter.Kind {
	case "artist":
		source = `SELECT id,name,CASE WHEN $3::boolean THEN yt_subs ELSE yt_plays END AS popularity,
			tags,NULL::uuid AS artist_id FROM artists`
	case "track":
		source = `SELECT t.id,t.name,t.yt_plays AS popularity,t.tags,owner.artist_id FROM tracks t
			JOIN artist_to_track owner ON owner.track_id=t.id AND owner.is_primary`
	case "album":
		source = `SELECT id,name,yt_plays AS popularity,tags,artist_id FROM catalog_albums`
	default:
		return domain.PopularitySample{}, fmt.Errorf("%w: неизвестный тип материала", domain.ErrInvalid)
	}

	// Для 3000 объектов исходные позиции равны 30, 60, ..., 3000.
	// При смещении позиции за концом списка продолжаются с его начала.
	sql := `WITH matching AS (
		SELECT id,name,popularity,artist_id FROM (` + source + `) catalog
		WHERE tags @> COALESCE($1::text[],'{}')
	), totals AS (
		SELECT count(popularity) AS total,count(*)-count(popularity) AS unrated,
			COALESCE(max(popularity),0) AS maximum FROM matching
	), limits AS (
		SELECT *, LEAST(total,100) AS size,GREATEST((total+99)/100-1,0) AS max_offset FROM totals
	), options AS (
		SELECT *, LEAST($2::bigint,max_offset) AS offset_value FROM limits
	), ranked AS (
		SELECT name,popularity,artist_id,row_number() OVER (ORDER BY popularity DESC,id) AS rank
		FROM matching WHERE popularity IS NOT NULL
	), points AS (
		SELECT r.rank,r.name,COALESCE(a.name,'') AS artist_name,
			CASE WHEN NOT $3::boolean THEN r.popularity END AS yt_plays,
			CASE WHEN $3::boolean THEN r.popularity END AS yt_subs
		FROM options o CROSS JOIN LATERAL generate_series(1,o.size) AS sample(i)
		JOIN ranked r ON r.rank=(i*o.total/NULLIF(o.size,0)-1+o.offset_value)%NULLIF(o.total,0)+1
		LEFT JOIN artists a ON a.id=r.artist_id
	)
	SELECT total,unrated,offset_value AS "offset",max_offset,
		CASE WHEN NOT $3::boolean THEN maximum END AS max_plays,
		CASE WHEN $3::boolean THEN maximum END AS max_subs,
		COALESCE((SELECT jsonb_agg(points ORDER BY rank) FROM points),'[]'::jsonb) AS points
	FROM options`

	return one[domain.PopularitySample](ctx, u.db, sql, []any{filter.Tags, filter.Offset, filter.Metric == "yt_subs"})
}
