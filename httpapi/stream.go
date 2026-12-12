package httpapi

import (
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/StuHelper/stuhelper-platform/transport"
	resources "github.com/StuHelper/stuhelper-resources"
)

// Streaming preflight has a fixed deadline. Once bytes start flowing, each
// socket write gets its own idle deadline and the service monitors upstream progress.
type streamResponseWriter struct {
	http.ResponseWriter
	onWrite func()
}

func (w *streamResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *streamResponseWriter) Write(p []byte) (int, error) {
	if w.onWrite != nil {
		w.onWrite()
	}
	return w.ResponseWriter.Write(p)
}

type stream struct {
	w             http.ResponseWriter
	kind, name    string
	etag          string
	contentRange  string
	contentLength int64
	bytes         int64
	status        int
	inline        bool
	written       bool
}

func formatContentDisposition(disposition, name string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '/' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned != "" && cleaned != "." && cleaned != ".." {
		if formatted := mime.FormatMediaType(disposition, map[string]string{"filename": cleaned}); formatted != "" {
			return formatted
		}
	}
	return disposition
}

func (s *stream) Write(b []byte) (int, error) {
	if !s.written {
		s.w.Header().Set("Content-Type", s.kind)
		disposition := "attachment"
		if s.inline {
			disposition = "inline"
			s.w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
		}
		s.w.Header().Set("Content-Disposition", formatContentDisposition(disposition, s.name))
		if s.etag != "" {
			s.w.Header().Set("Cache-Control", "private, no-cache")
			s.w.Header().Set("ETag", s.etag)
			s.w.Header().Set("Accept-Ranges", "bytes")
		}
		if s.contentLength > 0 {
			s.w.Header().Set("Content-Length", strconv.FormatInt(s.contentLength, 10))
		}
		if s.contentRange != "" {
			s.w.Header().Set("Content-Range", s.contentRange)
		}
		if s.status != 0 && s.status != http.StatusOK {
			s.w.WriteHeader(s.status)
		}
		s.written = true
	}
	n, err := s.w.Write(b)
	s.bytes += int64(n)
	return n, err
}

func parseByteRange(rangeHeader, ifRange, etag string, size int64) (*resources.ByteRange, bool) {
	if rangeHeader == "" {
		return nil, true
	}
	if cond := strings.TrimSpace(ifRange); cond != "" && cond != etag {
		return nil, true
	}
	if !strings.HasPrefix(rangeHeader, "bytes=") {
		return nil, true
	}
	spec := strings.TrimSpace(strings.TrimPrefix(rangeHeader, "bytes="))
	if spec == "" || size <= 0 {
		return nil, false
	}
	if strings.Contains(spec, ",") {
		return nil, true
	}
	startStr, endStr, ok := strings.Cut(spec, "-")
	if !ok || startStr == "" && endStr == "" {
		return nil, false
	}
	if startStr == "" {
		if strings.HasPrefix(endStr, "+") || strings.HasPrefix(endStr, "-") {
			return nil, false
		}
		suffix, err := strconv.ParseInt(endStr, 10, 64)
		if err != nil || suffix <= 0 {
			return nil, false
		}
		if suffix >= size {
			return &resources.ByteRange{Offset: 0, Length: size}, true
		} else {
			return &resources.ByteRange{Offset: size - suffix, Length: suffix}, true
		}
	}
	if strings.HasPrefix(startStr, "+") || strings.HasPrefix(startStr, "-") {
		return nil, false
	}
	start, err := strconv.ParseInt(startStr, 10, 64)
	if err != nil || start < 0 || start >= size {
		return nil, false
	}
	if endStr == "" {
		return &resources.ByteRange{Offset: start, Length: size - start}, true
	}
	if strings.HasPrefix(endStr, "+") || strings.HasPrefix(endStr, "-") {
		return nil, false
	}
	end, err := strconv.ParseInt(endStr, 10, 64)
	if err != nil || end < start {
		return nil, false
	}
	if end >= size {
		end = size - 1
	}
	return &resources.ByteRange{Offset: start, Length: end - start + 1}, true
}

func (h *handler) download(w http.ResponseWriter, r *http.Request, p resources.Principal) (any, error) {
	return h.file(w, r, p, false)
}
func (h *handler) preview(w http.ResponseWriter, r *http.Request, p resources.Principal) (any, error) {
	return h.file(w, r, p, true)
}
func (h *handler) file(w http.ResponseWriter, r *http.Request, p resources.Principal, inline bool) (any, error) {
	var out *stream
	e := h.s.StreamFileRange(r.Context(), p, r.PathValue("id"), r.URL.Query().Get("file_version_id"), func(meta resources.File) (io.Writer, *resources.ByteRange) {
		etag := "\"" + meta.SHA256 + "\""
		if transport.MatchesIfNoneMatch(r, etag) {
			w.Header().Set("Cache-Control", "private, no-cache")
			w.Header().Set("ETag", etag)
			w.Header().Set("Accept-Ranges", "bytes")
			if inline {
				w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
			}
			w.WriteHeader(http.StatusNotModified)
			return nil, nil
		}
		br, satisfiable := parseByteRange(r.Header.Get("Range"), r.Header.Get("If-Range"), etag, meta.Size)
		if !satisfiable {
			w.Header().Del("ETag")
			w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(meta.Size, 10))
			w.Header().Set("Accept-Ranges", "bytes")
			transport.WriteProblemJSON(w, r, http.StatusRequestedRangeNotSatisfiable, map[string]any{"code": resources.ErrInput.Error()})
			return nil, nil
		}
		kind := "application/octet-stream"
		if inline {
			kind = meta.ContentType
		}

		out = &stream{w: w, kind: kind, name: meta.Filename, inline: inline, etag: etag, contentLength: meta.Size, status: http.StatusOK}
		if br != nil {
			out.status = http.StatusPartialContent
			out.contentLength = br.Length
			out.contentRange = fmt.Sprintf("bytes %d-%d/%d", br.Offset, br.Offset+br.Length-1, meta.Size)
		}
		return out, br
	})
	if out != nil {
		if out.written && (e != nil || out.bytes != out.contentLength) {
			panic(http.ErrAbortHandler)
		}
		if e == nil && out.bytes != out.contentLength {
			return nil, resources.ErrUnavailable
		}
	}
	return nil, e
}
func (h *handler) downloadPackage(w http.ResponseWriter, r *http.Request, p resources.Principal) (any, error) {
	part, e := strconv.Atoi(r.PathValue("part"))
	if e != nil {
		return nil, resources.ErrInput
	}
	out := &stream{w: w, kind: "application/zip", name: "resources-part-" + strconv.Itoa(part) + ".zip"}
	e = h.s.DownloadPackage(r.Context(), p, r.PathValue("id"), part, out)
	if e != nil && out.written {
		panic(http.ErrAbortHandler)
	}
	return nil, e
}

func (h *handler) reviewDownload(w http.ResponseWriter, req *http.Request, p resources.Principal) (any, error) {
	query := req.URL.Query()
	var writer *stream
	e := h.s.StreamReviewFile(req.Context(), p, req.PathValue("version"), query.Get("file_version_id"), func(file resources.File) (io.Writer, error) {
		writer = &stream{w: w, kind: "application/octet-stream", name: file.Filename}
		if query.Get("preview") == "1" {
			switch file.ContentType {
			case "application/pdf", "image/png", "image/jpeg", "image/gif", "image/webp":
				writer.inline = true
				writer.kind = file.ContentType
			default:
				return nil, resources.ErrInput
			}
		}
		return writer, nil
	})
	if e != nil && writer != nil && writer.written {
		panic(http.ErrAbortHandler)
	}
	return nil, e
}
