package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/store"
)

const clipBundlePrefix = "music/clips/packs/"

type quizBundleJob struct {
	task   store.QuizClipTask
	number int
}

func (a *App) prepareQuizBundle(ctx context.Context, s domain.Settings, task store.QuizClipTask) error {
	job := quizBundleJob{task: task, number: task.Question.Number}
	err := a.buildQuizBundle(ctx, s, &job)
	if err == nil {
		return nil
	}

	message := ""
	if ctx.Err() == nil {
		message = "Не удалось опубликовать аудио пакета"
		if job.number > 0 {
			message = fmt.Sprintf("Не удалось подготовить клип для вопроса №%d", job.number)
		}

		a.log.ErrorContext(ctx, "подготовка аудио пакета", "pack_id", task.PackID, "question_number", job.number, "error", err)
	}

	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	return a.uow.FinishQuizClip(finish, job.task, "", message)
}

func (a *App) buildQuizBundle(ctx context.Context, s domain.Settings, job *quizBundleJob) error {
	started := time.Now()
	work, err := os.MkdirTemp("", "quiz-bundle-")
	if err != nil {
		return err
	}

	defer a.removeWork(ctx, work)

	filename := filepath.Join(work, "pack.mp3")
	clips, err := a.writeQuizBundle(ctx, s, job, filename)
	if err != nil {
		return err
	}

	job.number = 0
	if err := a.renewQuizBundle(ctx, s, job); err != nil {
		return err
	}

	// У попытки своё имя, поэтому просроченный обработчик не может перезаписать готовый пакет.
	name := uuid.NewString() + ".mp3"
	key := clipBundlePrefix + name
	upload, cancel := context.WithTimeout(ctx, time.Duration(s.TaskTimeoutSeconds)*time.Second)
	defer cancel()

	err = a.uow.WithStorageLock(upload, a.objects.URI(key), func(locked *store.UnitOfWork) error {
		putStarted := time.Now()
		if err := a.objects.PutClipBundle(upload, key, filename); err != nil {
			return err
		}

		putDuration := time.Since(putStarted)
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()

		if err := locked.FinishQuizBundle(finish, job.task, name, clips); err != nil {
			return err
		}

		a.log.InfoContext(ctx, "аудио пакета готово", "pack_id", job.task.PackID, "clips", len(clips),
			"put_ms", putDuration.Milliseconds(), "total_ms", time.Since(started).Milliseconds())

		return nil
	})

	return err
}

func (a *App) renewQuizBundle(ctx context.Context, s domain.Settings, job *quizBundleJob) error {
	lease, err := a.uow.RenewQuizClip(ctx, job.task, s.TaskTimeoutSeconds+30)
	if err == nil {
		job.task.Question.ClipLeaseUntil = lease
	}

	return err
}

func (a *App) writeQuizBundle(ctx context.Context, s domain.Settings, job *quizBundleJob, filename string) (
	clips []store.ClipRange, result error,
) {
	questions, err := a.uow.Packs.PendingQuizClips(ctx, job.task.PackID)
	if err != nil {
		return nil, err
	}
	if len(questions) == 0 {
		return nil, domain.ErrNotFound
	}

	bundle, err := os.Create(filename)
	if err != nil {
		return nil, err
	}

	defer func() { result = errors.Join(result, bundle.Close()) }()

	work := filepath.Dir(filename)
	input, output := filepath.Join(work, "source.mp3"), filepath.Join(work, "clip.mp3")
	clips = make([]store.ClipRange, 0, len(questions))

	var offset int64

	for _, q := range questions {
		job.number = q.Number
		if err := a.renewQuizBundle(ctx, s, job); err != nil {
			return nil, err
		}

		clipCtx, cancel := context.WithTimeout(ctx, time.Duration(s.TaskTimeoutSeconds)*time.Second)
		err := a.renderBundleClip(clipCtx, s, q, input, output)

		cancel()

		if err != nil {
			return nil, err
		}

		size, err := appendBundleClip(bundle, output)
		if err != nil {
			return nil, err
		}

		clips = append(clips, store.ClipRange{QuestionID: q.ID, ByteOffset: offset, ByteSize: size})
		offset += size
	}

	return clips, nil
}

func (a *App) renderBundleClip(ctx context.Context, s domain.Settings, q domain.Question, input, output string) error {
	d, err := a.clipDownload(ctx, q)
	if err != nil {
		return err
	}

	key, err := a.objects.Key(d.URI)
	if err != nil {
		return err
	}

	if err := a.objects.SaveLocal(ctx, key, input, s.MaxDownloadBytes); err != nil {
		return err
	}

	return (clipInput{Question: q}).render(ctx, s.FFmpeg, input, output)
}

func appendBundleClip(dst io.Writer, filename string) (size int64, result error) {
	file, err := os.Open(filename)
	if err != nil {
		return 0, err
	}

	defer func() { result = errors.Join(result, file.Close()) }()

	size, err = io.Copy(dst, file)
	if err == nil && size == 0 {
		err = errInvalidMP3
	}

	return size, err
}
