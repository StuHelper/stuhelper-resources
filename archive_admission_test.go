package resources_test

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"

	resources "github.com/StuHelper/stuhelper-resources"
)

type archiveAdmissionFiles struct {
	resources.Files
	count int
	bytes int64
	err   error
	calls int
}

func (a *archiveAdmissionFiles) ArchiveAdmissionLimits(context.Context) (int, int64, error) {
	a.calls++
	return a.count, a.bytes, a.err
}

func TestNewPackagesRespectLiveMediaLimitsAndPreserveAdmittedSnapshots(t *testing.T) {
	h := newFixture(t)
	h.cfg.MaxPackageBytes = 180
	media := &archiveAdmissionFiles{Files: h.files, count: 9, bytes: 1000}
	var err error
	h.s, err = resources.New(h.repo, resources.Dependencies{
		Authority: h.auth, Catalog: h.catalog, Files: media, Moderation: h.moderation,
	}, h.cfg)
	must(t, err)

	first := h.publish(t, h.draft(t, "archive-admission-first", "public"))
	second := h.publish(t, h.draft(t, "archive-admission-second", "public"))
	input := resources.PackageRequest{ResourceIDs: []string{first.ID, second.ID}}
	admitted, err := h.s.CreatePackage(h.ctx, reader, "before-media-tightening", input)
	must(t, err)
	if len(admitted.Parts) != 1 || len(admitted.Parts[0].Files) != 2 || admitted.Parts[0].Bytes != 120 {
		t.Fatalf("expected one admitted bundle with both files: %+v", admitted)
	}

	checkCaps := func(count int, bytes int64) {
		t.Helper()
		caps, err := h.s.CurrentCapabilities(h.ctx)
		must(t, err)
		if caps.MaxPackageFiles != count || caps.MaxPackageBytes != bytes || caps.MaxFileSize != h.cfg.MaxFileSize {
			t.Fatalf("expected %d files and %d bytes per package part, got %+v", count, bytes, caps)
		}
	}
	checkCaps(2, 180)

	checkSplit := func(key string) {
		t.Helper()
		result, err := h.s.CreatePackage(h.ctx, reader, key, input)
		must(t, err)
		if len(result.Parts) != 2 || result.Parts[0].Bytes != 60 || result.Parts[1].Bytes != 60 {
			t.Fatalf("expected two newly admitted parts: %+v", result)
		}
	}
	media.count, media.bytes = 1, 150
	checkCaps(1, 150)
	checkSplit("limited-by-media-count")
	media.count, media.bytes = 9, 70
	checkCaps(2, 70)
	checkSplit("limited-by-media-bytes")

	media.bytes = 59
	if _, err := h.s.CreatePackage(h.ctx, reader, "single-file-over-limit", input); !errors.Is(err, resources.ErrCapacity) {
		t.Fatalf("expected a capacity failure for an individually oversized file, got %v", err)
	}
	media.count = 0
	if _, err := h.s.CurrentCapabilities(h.ctx); !errors.Is(err, resources.ErrUnavailable) {
		t.Fatalf("invalid Media limits were published, got %v", err)
	}
	media.count, media.bytes, media.err = 9, 1000, errors.New("media policy unavailable")
	if _, err := h.s.CurrentCapabilities(h.ctx); !errors.Is(err, resources.ErrUnavailable) {
		t.Fatalf("caps fell back to stale limits, got %v", err)
	}
	if _, err := h.s.CreatePackage(h.ctx, reader, "media-policy-unavailable", input); !errors.Is(err, resources.ErrUnavailable) {
		t.Fatalf("new package was admitted without live limits, got %v", err)
	}

	beforeReplay := media.calls
	replayed, err := h.s.CreatePackage(h.ctx, reader, "before-media-tightening", input)
	must(t, err)
	read, err := h.s.GetPackage(h.ctx, reader, admitted.ID)
	must(t, err)
	if !reflect.DeepEqual(replayed, admitted) || !reflect.DeepEqual(read.Package, admitted) {
		t.Fatalf("original package changed: read=%+v replayed=%+v want=%+v", read.Package, replayed, admitted)
	}
	var delivered bytes.Buffer
	must(t, h.s.DownloadPackage(h.ctx, reader, admitted.ID, 1, &delivered))
	if delivered.String() != first.ID+"\n"+second.ID+"\n" || media.calls != beforeReplay {
		t.Fatalf("delivery of the saved bundle rechecked admission or changed files: got %q, policy reads %d", delivered.String(), media.calls-beforeReplay)
	}

	h.auth.set(reader.Key()+":download.public", true)
	if err := h.s.DownloadPackage(h.ctx, reader, admitted.ID, 1, &bytes.Buffer{}); !errors.Is(err, resources.ErrDenied) {
		t.Fatalf("admitted bundle bypassed revocation, got %v", err)
	}
}
