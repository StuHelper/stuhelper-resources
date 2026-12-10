package resources_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	r "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/httpapi"
)

func addAttachment(h *fixture, id, name, digest string) r.File {
	file := r.File{VersionID: id, Filename: name, ContentType: "application/pdf", Size: 60, SHA256: strings.Repeat(digest, 64)}
	h.files.items[id] = r.FileEvidence{File: file, Owner: uploader, SchoolID: "school", Module: "resources", State: "awaiting_approval", Access: "public"}
	return file
}

func TestFileSetReusesDraftAndResubmitsWithNewReview(t *testing.T) {
	h := newFixture(t)
	draft := h.draft(t, "attachment-draft", "public")
	old := *draft.Proposal.File
	newFile := addAttachment(h, "exercise", "习题.pdf", "c")
	replacement := addAttachment(h, "solutions", "答案.pdf", "d")
	write := r.FileSet{Revision: draft.Revision, MediaVersionIDs: []string{old.VersionID, newFile.VersionID}}
	if _, err := h.s.SetFiles(h.ctx, reader, draft.ID, "foreign-files", write); !errors.Is(err, r.ErrDenied) {
		t.Fatalf("foreign file write: %v", err)
	}
	if _, err := h.s.SetFiles(h.ctx, uploader, draft.ID, "duplicate-files", r.FileSet{Revision: draft.Revision, MediaVersionIDs: []string{old.VersionID, old.VersionID}}); !errors.Is(err, r.ErrInput) {
		t.Fatalf("duplicate attachments: %v", err)
	}
	if _, err := h.s.SetFiles(h.ctx, uploader, draft.ID, "missing-file", r.FileSet{Revision: draft.Revision, MediaVersionIDs: []string{newFile.VersionID, "unknown"}}); !errors.Is(err, r.ErrNotFound) {
		t.Fatalf("invalid second file: %v", err)
	}
	saved, err := h.s.SetFiles(h.ctx, uploader, draft.ID, "save-files", write)
	must(t, err)
	if saved.Proposal.ID != draft.Proposal.ID || !reflect.DeepEqual(saved.Proposal.Metadata, draft.Proposal.Metadata) || !reflect.DeepEqual(saved.Proposal.Files, []r.File{old, newFile}) {
		t.Fatalf("unexpected draft after attaching: %+v", saved.Proposal)
	}
	replay, err := h.s.SetFiles(h.ctx, uploader, draft.ID, "save-files", write)
	must(t, err)
	if replay.Revision != saved.Revision || replay.Proposal.ID != saved.Proposal.ID {
		t.Fatalf("file write replayed a different result: %+v", replay)
	}
	if _, err := h.s.SetFiles(h.ctx, uploader, draft.ID, "stale-files", write); !errors.Is(err, r.ErrConflict) {
		t.Fatalf("stale attachment revision: %v", err)
	}
	write.Revision = saved.Revision
	write.MediaVersionIDs[0] = replacement.VersionID
	edited, err := h.s.SetFiles(h.ctx, uploader, draft.ID, "edit-files", write)
	must(t, err)
	if edited.Proposal.ID != draft.Proposal.ID || edited.Proposal.File.VersionID != replacement.VersionID {
		t.Fatalf("file edit allocated another draft: %+v", edited.Proposal)
	}
	var count int
	must(t, h.db.QueryRow(context.Background(), `SELECT count(*) FROM resources.versions WHERE resource_id=$1`, draft.ID).Scan(&count))
	if count != 1 {
		t.Fatalf("wanted one version after draft edits, got %d", count)
	}
	pending, err := h.s.Submit(h.ctx, uploader, draft.ID, "first-review", r.Command{Revision: edited.Revision})
	must(t, err)
	h.drain(t)
	resubmitted, err := h.s.SetFiles(h.ctx, uploader, draft.ID, "replace-pending", r.FileSet{
		Revision: pending.Revision, MediaVersionIDs: []string{old.VersionID, replacement.VersionID}, Submit: true,
	})
	must(t, err)
	if resubmitted.Proposal.ID == pending.Proposal.ID || resubmitted.Proposal.State != "pending" ||
		!reflect.DeepEqual(resubmitted.Proposal.Metadata, pending.Proposal.Metadata) || !reflect.DeepEqual(resubmitted.Proposal.Files, []r.File{old, replacement}) {
		t.Fatalf("invalid pending replacement: %+v", resubmitted.Proposal)
	}
	h.drain(t)
	if _, err := h.s.InspectReview(h.ctx, manager, pending.Proposal.ID); !errors.Is(err, r.ErrReviewSuperseded) {
		t.Fatalf("old review still reachable: %v", err)
	}
	if _, err := h.s.ApplyDecision(h.ctx, manager, draft.ID, "late-review", r.AdminDecision{ID: "late-review", VersionID: pending.Proposal.ID, Revision: pending.Revision, Action: "approve"}); !errors.Is(err, r.ErrConflict) {
		t.Fatalf("old review affected the new attachment set: %v", err)
	}
	must(t, h.db.QueryRow(context.Background(), `SELECT count(*) FROM resources.versions WHERE resource_id=$1 AND data->'Version'->>'state' IN ('draft','pending')`, draft.ID).Scan(&count))
	if count != 1 {
		t.Fatalf("wanted one current proposal, got %d", count)
	}
}

type stagedPublication struct {
	r.Files
	file  string
	ready bool
}

func (f *stagedPublication) Publish(ctx context.Context, in r.Publication) (string, bool, error) {
	ref, ready, err := f.Files.Publish(ctx, in)
	return ref, ready && (in.MediaVersionID != f.file || f.ready), err
}

func TestFileSetPublishesAllAttachmentsTogether(t *testing.T) {
	h := newFixture(t)
	current := h.publish(t, h.draft(t, "old-publication", "public"))
	first := addAttachment(h, "questions", "试卷.pdf", "c")
	second := addAttachment(h, "answers", "答案.pdf", "d")
	port := &stagedPublication{Files: h.files, file: second.VersionID}
	service, err := r.New(h.repo, r.Dependencies{Authority: h.auth, Catalog: h.catalog, Files: port, Moderation: h.moderation}, h.cfg)
	must(t, err)
	h.s = service
	draft, err := h.s.SetFiles(h.ctx, uploader, current.ID, "replace-published", r.FileSet{
		Revision: current.Revision, MediaVersionIDs: []string{first.VersionID, second.VersionID}, Submit: true,
	})
	must(t, err)
	h.drain(t)
	_, err = h.s.ApplyDecision(h.ctx, manager, current.ID, "approve-attachments", r.AdminDecision{ID: "approve-attachments", VersionID: draft.Proposal.ID, Revision: draft.Revision, Action: "approve"})
	must(t, err)
	h.drain(t)
	visible, err := h.s.Get(h.ctx, reader, current.ID)
	must(t, err)
	if visible.Current.ID != current.Current.ID {
		t.Fatal("a partially prepared set replaced the publication")
	}
	if err := h.s.StreamFileRange(h.ctx, reader, current.ID, first.VersionID, func(r.File) (io.Writer, *r.ByteRange) {
		t.Fatal("served an attachment before activation")
		return io.Discard, nil
	}); !errors.Is(err, r.ErrNotFound) {
		t.Fatalf("download for an incomplete publication: %v", err)
	}
	port.ready = true
	h.clock.Add(time.Minute)
	h.drain(t)
	visible, err = h.s.Get(h.ctx, reader, current.ID)
	must(t, err)
	if visible.Current.ID != draft.Proposal.ID || !reflect.DeepEqual(visible.Current.Files, []r.File{first, second}) {
		t.Fatalf("published set: %+v", visible.Current)
	}
	if h.files.writes != 3 {
		t.Fatalf("publication retried with a new effect: %d writes", h.files.writes)
	}
	pack, err := h.s.CreatePackage(h.ctx, reader, "package-all", r.PackageRequest{ResourceIDs: []string{current.ID}})
	must(t, err)
	if len(pack.Parts) != 2 || !reflect.DeepEqual(pack.Parts[0].Files, []r.File{first}) || !reflect.DeepEqual(pack.Parts[1].Files, []r.File{second}) {
		t.Fatalf("package skipped attachments: %+v", pack.Parts)
	}
	h.auth.set(reader.Key()+":download.public", true)
	if _, err := h.s.GetPackage(h.ctx, reader, pack.ID); !errors.Is(err, r.ErrDenied) {
		t.Fatalf("package kept revoked access: %v", err)
	}
}

func TestAttachmentHTTPSelectionAndLegacyResponse(t *testing.T) {
	h := newFixture(t)
	draft := h.draft(t, "attachment-http", "public")
	first := *draft.Proposal.File
	second := addAttachment(h, "second", "answers.pdf", "d")
	handler, err := httpapi.New(h.s, authenticator{})
	must(t, err)
	handler = contractValidatingHandler(t, handler)
	call := func(method, path, account string, expanded bool, body []byte, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+account)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "http-attachments-set")
		}
		if expanded {
			req.Header.Set("X-StuHelper-Resource-Files", "1")
		}
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != status {
			t.Fatalf("%s %s returned %d, wanted %d: %s", method, path, out.Code, status, out.Body)
		}
		return out
	}
	item := "/api/v1/resources/items/" + draft.ID
	body, err := json.Marshal(r.FileSet{Revision: draft.Revision, MediaVersionIDs: []string{first.VersionID, second.VersionID}})
	must(t, err)
	var saved r.Resource
	must(t, json.Unmarshal(call(http.MethodPut, item+"/files", "owner", false, body, 200).Body.Bytes(), &saved))
	if !reflect.DeepEqual(saved.Proposal.Files, []r.File{first, second}) {
		t.Fatalf("file set response: %+v", saved)
	}
	legacy := call(http.MethodGet, item, "owner", false, nil, 200).Body.String()
	if strings.Contains(legacy, `"files":`) || !strings.Contains(legacy, first.Filename) {
		t.Fatalf("legacy response changed: %s", legacy)
	}
	review := "/api/v1/resources/review/" + saved.Proposal.ID + "/file?preview=1&file_version_id=" + second.VersionID
	call(http.MethodGet, review, "reader", true, nil, 403)
	if got := call(http.MethodGet, review, "global", true, nil, 200).Header().Get("Content-Disposition"); !strings.Contains(got, second.Filename) {
		t.Fatalf("review returned first file: %s", got)
	}
	published := h.publish(t, saved)
	full := call(http.MethodGet, item, "reader", true, nil, 200).Body.String()
	if !strings.Contains(full, `"files":`) || !strings.Contains(full, second.Filename) {
		t.Fatalf("expanded response is missing attachments: %s", full)
	}
	out := call(http.MethodGet, item+"/download?file_version_id="+second.VersionID, "reader", true, nil, 200)
	if !strings.Contains(out.Header().Get("Content-Disposition"), second.Filename) ||
		!strings.HasPrefix(out.Body.String(), "ref-"+second.VersionID) {
		t.Fatalf("download delivered a different attachment: %v", out.Header())
	}
	call(http.MethodGet, item+"/download?file_version_id=unknown", "reader", true, nil, 404)
	duplicates, err := h.s.FindDuplicates(h.ctx, uploader, "school", "course", second.SHA256)
	must(t, err)
	if len(duplicates.Items) != 1 || duplicates.Items[0].VersionID != published.Current.ID || duplicates.Items[0].Filename != second.Filename {
		t.Fatalf("duplicate search missed secondary attachment: %+v", duplicates)
	}
}
