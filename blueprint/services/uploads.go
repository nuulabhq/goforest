package services

import (
	"io"
	"os"
	"strconv"
	"sync"
	"time"

	forest "github.com/nuulabhq/goforest"
)

type uploadProgress struct {
	Key    string `json:"key"`
	Bucket string `json:"bucket"`
	ID     string `json:"id"`
	Size   int64  `json:"size"`
	Offset int64  `json:"offset"`
}
type upload struct {
	mu                                sync.Mutex
	status                            uploadProgress
	path, bucket, key, content, owner string
	file                              *os.File
	timer                             *time.Timer
}

func (u *upload) erase() {
	if u.timer != nil {
		u.timer.Stop()
	}
	if u.file != nil {
		_ = u.file.Close()
		_ = os.Remove(u.file.Name())
		u.file = nil
	}
}

type initiation struct {
	Size        int64  `json:"size"`
	ContentType string `json:"content_type"`
}

func (s *Server) startUpload(c *forest.Ctx, r initiation) (uploadProgress, error) {
	p, path, err := s.location(c, "write")
	if err != nil {
		return uploadProgress{}, err
	}
	if r.Size < 0 || r.Size > s.opts.MaxUploadBytes || len(r.ContentType) > 200 {
		return uploadProgress{}, forest.BadRequest("invalid upload size or type")
	}
	f := &s.files
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || len(f.parts) >= 64 {
		return uploadProgress{}, forest.TooManyRequests("upload capacity reached")
	}
	tmp, err := os.CreateTemp("", "forest-private-part-")
	if err != nil {
		return uploadProgress{}, forest.ServiceUnavailable("temporary storage unavailable")
	}
	id := token()
	u := &upload{status: uploadProgress{ID: id, Size: r.Size, Key: c.Param("key"), Bucket: c.Param("bucket")}, owner: account(p), path: path, key: c.Param("key"), bucket: c.Param("bucket"), content: r.ContentType, file: tmp}
	f.parts[id] = u
	u.timer = time.AfterFunc(time.Hour, func() { f.release(id) })
	return u.status, nil
}

func (f *fileState) release(id string) {
	f.mu.Lock()
	u := f.parts[id]
	delete(f.parts, id)
	f.mu.Unlock()
	if u != nil {
		u.mu.Lock()
		u.erase()
		u.mu.Unlock()
	}
}

func (s *Server) findUpload(c *forest.Ctx) (*upload, error) {
	p, err := s.require(c)
	if err != nil {
		return nil, err
	}
	f := &s.files
	f.mu.Lock()
	u := f.parts[c.Param("id")]
	f.mu.Unlock()
	if u == nil || u.owner != account(p) || !s.allowedFile(c, p, "write", u.bucket, u.key) {
		return nil, forest.NotFound("upload not found")
	}
	return u, nil
}
func (s *Server) uploadStatus(c *forest.Ctx) error {
	u, err := s.findUpload(c)
	if err != nil {
		return err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.file == nil {
		return forest.NotFound("upload closed")
	}
	return c.OK(u.status)
}
func (s *Server) appendPart(c *forest.Ctx) error {
	u, err := s.findUpload(c)
	if err != nil {
		return err
	}
	offset, err := strconv.ParseInt(c.Header("Upload-Offset"), 10, 64)
	if err != nil || offset < 0 {
		return forest.BadRequest("expected Upload-Offset")
	}
	const limit = 4 << 20
	b, err := io.ReadAll(io.LimitReader(c.Request().Body, limit+1))
	if err != nil || len(b) == 0 || len(b) > limit {
		return forest.BadRequest("expected 1 byte to 4 MiB per part")
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.file == nil {
		return forest.NotFound("upload closed")
	}
	if u.status.Offset != offset {
		return forest.Conflict("check upload status before resuming")
	}
	if int64(len(b)) > u.status.Size-offset {
		return forest.BadRequest("part exceeds upload size")
	}
	if _, err = u.file.WriteAt(b, offset); err != nil {
		return diskError(err)
	}
	u.status.Offset += int64(len(b))
	return c.OK(u.status)
}
func (s *Server) finishUpload(c *forest.Ctx) error {
	u, err := s.findUpload(c)
	if err != nil {
		return err
	}
	if err := s.persistUpload(c, u); err != nil {
		return err
	}
	s.files.release(c.Param("id"))
	return nil
}
func (s *Server) persistUpload(c *forest.Ctx, u *upload) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.file == nil {
		return forest.NotFound("upload closed")
	}
	if u.status.Size != u.status.Offset {
		return forest.Conflict("incomplete upload")
	}
	if _, err := u.file.Seek(0, io.SeekStart); err != nil {
		return diskError(err)
	}
	if err := s.store(c, u.path, u.key, u.content, io.LimitReader(u.file, u.status.Size)); err != nil {
		return err
	}
	u.erase()
	return nil
}
func (s *Server) abortUpload(c *forest.Ctx) error {
	if _, err := s.findUpload(c); err != nil {
		return err
	}
	s.files.release(c.Param("id"))
	return c.NoContent()
}
