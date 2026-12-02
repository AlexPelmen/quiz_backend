UPDATE parse_runs
SET status='stopped', lease_until=NULL, updated_at=now(),
    error='Разовый режим дозаполнения метаданных отключён'
WHERE provider='yt_music_metadata' AND status IN ('pending','running','stopping');
