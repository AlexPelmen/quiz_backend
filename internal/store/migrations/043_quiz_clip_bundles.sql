CREATE TABLE quiz_clip_ranges (
    question_id uuid PRIMARY KEY REFERENCES quiz_questions(id) ON DELETE CASCADE,
    bundle_name text NOT NULL CHECK (bundle_name <> ''),
    byte_offset bigint NOT NULL CHECK (byte_offset >= 0),
    byte_size bigint NOT NULL CHECK (byte_size > 0)
);

CREATE INDEX quiz_clip_ranges_bundle ON quiz_clip_ranges(bundle_name);
