package httpapi

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"devkeeper.com/quiz/internal/service"
)

func (a *api) serveClip(c *gin.Context, clip service.AudioClip, err error) {
	if err != nil || clip.Size == 0 {
		a.serveFile(c, clip.Path, err)
		return
	}

	etag := fmt.Sprintf(`"%s-%d"`, path.Base(clip.Path), clip.Offset)
	c.Header("ETag", etag)
	c.Header("Accept-Ranges", "bytes")

	headers := c.Request.Header
	if match := headers.Get("If-Match"); match != "" && !clipETagMatches(match, etag, false) {
		c.Status(http.StatusPreconditionFailed)
		return
	}
	if clipETagMatches(headers.Get("If-None-Match"), etag, true) {
		c.Status(http.StatusNotModified)
		return
	}

	raw := headers.Get("Range")
	validator := headers.Get("If-Range")
	if strings.Contains(raw, ",") || (validator != "" && validator != etag) {
		raw = ""
	}

	from, end, ok := clipResponseRange(raw, clip.Size)
	if !ok {
		c.Header("Content-Range", fmt.Sprintf("bytes */%d", clip.Size))
		c.Status(http.StatusRequestedRangeNotSatisfiable)
		return
	}

	a.streamClipRange(c, clip, clipSelection{from: from, end: end, partial: raw != ""})
}

func clipETagMatches(header, etag string, weak bool) bool {
	for tag := range strings.SplitSeq(header, ",") {
		tag := strings.TrimSpace(tag)
		if weak {
			tag = strings.TrimPrefix(tag, "W/")
		}
		if tag == etag || tag == "*" {
			return true
		}
	}

	return false
}

func clipResponseRange(header string, size int64) (from, end int64, ok bool) {
	if header == "" {
		return 0, size, true
	}

	span, bytes := strings.CutPrefix(header, "bytes=")
	left, right, split := strings.Cut(span, "-")
	if !bytes || !split {
		return 0, 0, false
	}

	if left == "" {
		suffix, err := strconv.ParseUint(right, 10, 63)
		if err != nil || suffix == 0 {
			return 0, 0, false
		}

		return size - min(int64(suffix), size), size, true
	}

	start, err := strconv.ParseUint(left, 10, 63)
	if err != nil || start >= uint64(size) {
		return 0, 0, false
	}
	if right == "" {
		return int64(start), size, true
	}

	last, err := strconv.ParseUint(right, 10, 63)
	if err != nil || last < start {
		return 0, 0, false
	}

	return int64(start), min(int64(last), size-1) + 1, true
}

type clipSelection struct {
	from, end int64
	partial   bool
}

func (a *api) streamClipRange(c *gin.Context, clip service.AudioClip, selection clipSelection) {
	ctx := c.Request.Context()
	from, end := selection.from, selection.end
	start, stop := clip.Offset+from, clip.Offset+end-1
	upstream := make(http.Header)
	upstream.Set("Range", fmt.Sprintf("bytes=%d-%d", start, stop))
	// Провайдер определяет диапазон относительно всего MP3, клиент — относительно клипа.
	obj, err := a.app.OpenObject(ctx, clip.Path, upstream)
	if err == nil {
		expected := fmt.Sprintf("bytes %d-%d/", start, stop)
		if obj.ContentRange == nil || !strings.HasPrefix(*obj.ContentRange, expected) ||
			(obj.ContentLength != nil && *obj.ContentLength != end-from) {
			err = errors.Join(errors.New("S3 вернул неожиданный диапазон MP3"), obj.Body.Close())
		}
	}
	if err != nil {
		for _, header := range []string{"Content-Type", "Content-Disposition", "ETag", "Accept-Ranges"} {
			c.Writer.Header().Del(header)
		}

		a.respond(c, nil, err)
		return
	}

	status := http.StatusOK
	if selection.partial {
		c.Header("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, end-1, clip.Size))
		status = http.StatusPartialContent
	}

	c.Header("Content-Length", strconv.FormatInt(end-from, 10))
	c.Status(status)
	c.Writer.WriteHeaderNow()

	_, err = io.CopyN(c.Writer, obj.Body, end-from)
	if err := errors.Join(err, obj.Body.Close()); err != nil && ctx.Err() == nil {
		a.log.WarnContext(ctx, "поток MP3 из S3 прерван", "path", c.Request.URL.Path, "error", err)
	}
}
