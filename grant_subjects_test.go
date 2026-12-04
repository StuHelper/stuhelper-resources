package resources_test

import (
	"context"
	"errors"
	"testing"

	resources "github.com/StuHelper/stuhelper-resources"
)

type grantDirectoryFunc func(context.Context, resources.Principal, string, []resources.Principal) (map[resources.Principal]resources.GrantSubject, error)

func (f grantDirectoryFunc) GrantSubjects(ctx context.Context, actor resources.Principal, school string, subjects []resources.Principal) (map[resources.Principal]resources.GrantSubject, error) {
	return f(ctx, actor, school, subjects)
}

func TestGrantListReadsCurrentSubjectLabelsOnlyAfterAuthorization(t *testing.T) {
	h := newFixture(t)
	item := h.publish(t, h.draft(t, "grant-display", "public"))
	for _, subject := range []resources.Principal{reader, uploader} {
		_, err := h.s.PutGrant(h.ctx, manager, item.ID, subject.Subject, subject.Subject, resources.GrantWrite{SubjectKey: subject.Key()})
		must(t, err)
	}
	calls := 0
	directory := grantDirectoryFunc(func(_ context.Context, actor resources.Principal, school string, subjects []resources.Principal) (map[resources.Principal]resources.GrantSubject, error) {
		calls++
		if actor != manager || school != "school" || len(subjects) != 2 || subjects[0] != reader || subjects[1] != uploader {
			t.Fatalf("grant lookup targets: %+v", subjects)
		}
		return map[resources.Principal]resources.GrantSubject{reader: {Label: "访客昵称", ShortID: "p0123"}}, nil
	})
	svc, err := resources.New(h.repo, resources.Dependencies{
		Authority: h.auth, Catalog: h.catalog, Files: h.files, Moderation: h.moderation, GrantSubjects: directory,
	}, h.cfg)
	must(t, err)
	if _, err = svc.Grants(h.ctx, reader, item.ID, 10, ""); !errors.Is(err, resources.ErrDenied) || calls != 0 {
		t.Fatalf("unauthorized grant request opened directory: calls=%d err=%v", calls, err)
	}
	page, err := svc.Grants(h.ctx, manager, item.ID, 10, "")
	must(t, err)
	if calls != 1 || len(page.Items) != 2 || page.Items[0].SubjectLabel != "访客昵称" ||
		page.Items[0].SubjectShortID != "p0123" || page.Items[1].SubjectLabel != "" || page.Items[1].SubjectShortID != "" {
		t.Fatalf("current grant display hints: %+v (calls=%d)", page, calls)
	}
}
