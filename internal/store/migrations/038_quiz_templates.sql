CREATE TABLE quiz_templates (
    id uuid PRIMARY KEY,
    name text NOT NULL CHECK (length(trim(name)) > 0),
    settings jsonb NOT NULL CHECK (jsonb_typeof(settings) = 'object'),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX quiz_templates_name ON quiz_templates(lower(name));

ALTER TABLE quiz_rounds
    ADD COLUMN name text NOT NULL DEFAULT '',
    ADD COLUMN description text NOT NULL DEFAULT '';

ALTER TABLE quiz_questions
    ADD COLUMN kind text NOT NULL DEFAULT '',
    ADD COLUMN answer_type text NOT NULL DEFAULT '',
    ADD COLUMN hint_type text NOT NULL DEFAULT '',
    ADD COLUMN hint_text text NOT NULL DEFAULT '',
    ADD COLUMN guess_seconds integer NOT NULL DEFAULT 30 CHECK (guess_seconds >= 1),
    ADD COLUMN last_seconds integer NOT NULL DEFAULT 5 CHECK (last_seconds >= 0),
    DROP CONSTRAINT quiz_questions_check;

ALTER TABLE quiz_questions ADD CONSTRAINT quiz_questions_clip_bounds CHECK (
    (sound_download_id IS NULL AND track_start_sec IS NULL AND track_finish_sec IS NULL) OR
    (sound_download_id IS NOT NULL AND track_start_sec IS NOT NULL AND track_finish_sec IS NOT NULL
     AND track_start_sec >= 0 AND track_finish_sec > track_start_sec
     AND track_finish_sec - track_start_sec <= guess_seconds)
);

ALTER TABLE quiz_question_answers ADD COLUMN counted boolean NOT NULL DEFAULT false;

UPDATE quiz_question_answers a SET counted=true
FROM quiz_questions q JOIN quiz_round_results r ON r.round_id=q.round_id
WHERE q.id=a.question_id AND r.attempt_id=a.attempt_id;

CREATE OR REPLACE VIEW question_feedback_context AS
SELECT q.id AS question_id, p.name AS pack_name, COALESCE(NULLIF(q.kind,''),r.type) AS round_type,
       q.number, q.deleted, q.primary_text, q.secondary_text, q.answer, q.artist_id, q.track_id,
       COALESCE(NULLIF(q.answer_info->>'artist',''),a.name,'') AS artist_name,
       COALESCE(NULLIF(q.answer_info->>'track',''),t.name,'') AS track_name,
       COALESCE(NULLIF(q.answer_info->>'album',''),al.name,'') AS album_name,
       COALESCE(NULLIF(a.yt_music_url,''),'https://music.youtube.com/channel/' || a.yt_music_id,'') AS yt_music_url,
       COALESCE((SELECT jsonb_agg(jsonb_build_object('id',album.id,'name',album.name) ORDER BY album.name,album.id)
           FROM albums album WHERE album.id=q.album_id OR EXISTS (
               SELECT 1 FROM quiz_question_album_refs ar WHERE ar.question_id=q.id AND ar.album_id=album.id
           )),'[]'::jsonb) AS albums,
       COALESCE((SELECT jsonb_agg(other.name ORDER BY owner.is_primary DESC,other.name,other.id)
           FROM (
               SELECT artist_id,is_primary FROM artist_to_track WHERE track_id=q.track_id
               UNION ALL
               SELECT artist_id,is_primary FROM artist_to_album WHERE album_id=q.album_id
           ) owner JOIN artists other ON other.id=owner.artist_id
           WHERE owner.artist_id<>q.artist_id),'[]'::jsonb) AS coartists,
       COALESCE(q.image_download_id,cover.id) AS image_download_id,
       COALESCE(g.rectangles,'[]'::jsonb) AS cover_rectangles,
       COALESCE(q.image_download_id,logo.id,CASE WHEN (q.answer_type='track' OR (q.answer_type='' AND r.type='track_vowels')) THEN album_cover.id END) AS answer_image_download_id,
       COALESCE(CASE WHEN (q.answer_type='track' OR (q.answer_type='' AND r.type='track_vowels')) THEN al.release_date END,'') AS release_date,
       q.track_start_sec, q.track_finish_sec, q.clip_name,
       q.clip_name<>'' AS has_audio, (q.image_download_id IS NOT NULL OR cover.id IS NOT NULL) AS has_image,
       (q.image_download_id IS DISTINCT FROM COALESCE(q.image_download_id,logo.id,
           CASE WHEN (q.answer_type='track' OR (q.answer_type='' AND r.type='track_vowels')) THEN album_cover.id END)) AS has_answer_image, q.kind, q.answer_type, q.hint_text
FROM quiz_questions q
JOIN quiz_rounds r ON r.id=q.round_id
JOIN quiz_packs p ON p.id=r.pack_id
LEFT JOIN artists a ON a.id=q.artist_id
LEFT JOIN tracks t ON t.id=q.track_id
LEFT JOIN albums al ON al.id=COALESCE(q.album_id,t.album_id)
LEFT JOIN album_guessing g ON COALESCE(NULLIF(q.kind,''),r.type)='artist_by_cover' AND g.album_id=al.id
    AND g.cover_download_id=al.cover_download_id AND g.approved
LEFT JOIN downloads cover ON cover.id=g.cover_download_id AND cover.status='finished'
LEFT JOIN downloads logo ON logo.id=a.logo_download_id AND logo.status='finished'
LEFT JOIN downloads album_cover ON album_cover.id=al.cover_download_id AND album_cover.status='finished';
