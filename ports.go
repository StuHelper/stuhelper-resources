package resources

import (
	"context"
	"io"
)

// Inspection is the minimal current content state for the moderation router.
// The account must have the current school-scoped moderation permission.
type Inspection struct {
	ResourceID, VersionID, SchoolID, Owner, Title, Description, State string
	Revision                                                          int64
	Visible                                                           bool
}

func (s *Service) InspectReview(ctx context.Context, p Principal, versionID string) (Inspection, error) {
	var out Inspection
	if !validID(versionID) {
		return out, ErrInput
	}
	v, e := s.version(ctx, versionID)
	if e != nil {
		return out, e
	}
	r, e := s.record(ctx, v.ResourceID)
	if e != nil {
		return out, e
	}
	if e = s.auth(ctx, p, "moderation.inspect", r.SchoolID); e != nil {
		return out, e
	}
	if r.ProposalID != versionID && r.ActiveID != versionID {
		return out, ErrReviewSuperseded
	}
	return Inspection{ResourceID: r.ID, VersionID: versionID, SchoolID: r.SchoolID, Owner: r.Owner.Key(), Title: v.Version.Metadata.Title, Description: v.Version.Metadata.Description, State: v.Version.State, Revision: r.Revision, Visible: r.ActiveID == versionID && r.State == "published"}, nil
}

// OwnReviewReference returns a stable item reference for an owner's review
// receipt. A retained old version may refer to the same owner-facing item.
func (s *Service) OwnReviewReference(ctx context.Context, p Principal, versionID string) (string, error) {
	if !p.Valid() {
		return "", ErrUnauthenticated
	}
	if !validID(versionID) {
		return "", ErrInput
	}
	version, err := s.version(ctx, versionID)
	if err != nil {
		return "", err
	}
	resource, err := s.record(ctx, version.ResourceID)
	if err != nil {
		return "", err
	}
	if resource.Owner != p {
		return "", ErrNotFound
	}
	if err := s.auth(ctx, p, "request", resource.SchoolID); err != nil {
		return "", err
	}
	return resource.ID, nil
}

type FileBinding struct{ VersionID, MediaVersionID, ReferenceID, PublicationID string }

// AuthorizeFile checks the binding against the current proposal or published version.
func (s *Service) AuthorizeFile(ctx context.Context, p Principal, b FileBinding, action string) error {
	versionID, mediaVersionID := b.VersionID, b.MediaVersionID
	if !validID(versionID) || !validID(mediaVersionID) {
		return ErrInput
	}
	v, e := s.version(ctx, versionID)
	if e != nil {
		return e
	}
	r, e := s.record(ctx, v.ResourceID)
	if e != nil {
		return e
	}
	if _, ok := v.Version.Attachment(mediaVersionID); !ok {
		return ErrDenied
	}
	ref := v.referenceFor(mediaVersionID)
	switch action {
	case "download":
		if b.ReferenceID == "" || b.ReferenceID != ref {
			return ErrDenied
		}
		_, err := s.access(ctx, p, r, v, nil)
		return err
	case "publish":
		if e = s.auth(ctx, p, "media.publish", r.SchoolID); e != nil {
			return e
		}
		jobID := publicationJobID(r.ID, v)
		if !publicationCurrent(r, v, jobID) || b.PublicationID != fileOperationID(jobID, v.Version, mediaVersionID) {
			return ErrDenied
		}
		return s.repo.Transaction(ctx, func(tx Transaction) error { _, e := currentCategory(tx, v.Version.Metadata); return e })
	case "release":
		if e = s.auth(ctx, p, "media.release", r.SchoolID); e != nil {
			return e
		}
		if b.ReferenceID == "" || (ref == b.ReferenceID && (r.ActiveID == versionID || (r.ProposalID == versionID && r.State != "blocked" && v.Version.State == "preparing"))) {
			return ErrDenied
		}
		return nil
	default:
		return ErrInput
	}
}

func (s *Service) ReviewResource(ctx context.Context, p Principal, versionID string) (Resource, error) {
	v, e := s.InspectReview(ctx, p, versionID)
	if e != nil {
		return Resource{}, e
	}
	var out Resource
	e = s.repo.Transaction(ctx, func(tx Transaction) error {
		record, e := tx.Record(v.ResourceID)
		if e != nil {
			return e
		}
		if record.ProposalID != versionID && record.ActiveID != versionID {
			return ErrReviewSuperseded
		}
		out, e = ownerView(tx, record, p)
		return e
	})
	if e == nil {
		s.completeResourceAccess(ctx, p, &out)
	}
	return out, e
}
func (s *Service) DownloadReviewFile(ctx context.Context, p Principal, versionID string, w io.Writer) error {
	return s.StreamReviewFile(ctx, p, versionID, "", func(File) (io.Writer, error) { return w, nil })
}

func (s *Service) StreamReviewFile(ctx context.Context, p Principal, versionID, fileID string, open func(File) (io.Writer, error)) error {
	if !optionalID(fileID) {
		return ErrInput
	}
	entry, err := s.ReviewResource(ctx, p, versionID)
	if err != nil {
		return err
	}
	if entry.State == "blocked" {
		return ErrDenied
	}
	version := entry.Proposal
	if version == nil || version.ID != versionID {
		version = entry.Current
	}
	if version == nil || version.ID != versionID {
		return ErrNotFound
	}
	file, ok := version.Attachment(fileID)
	if !ok {
		return ErrNotFound
	}
	w, err := open(file)
	if err != nil {
		return err
	}
	return s.withStreamIdleTimeout(ctx, w, func(streamCtx context.Context, out io.Writer) error {
		return s.deps.Files.ReviewDownload(streamCtx, p, versionID, file.VersionID, out)
	})
}

// InspectComplaint returns only target routing metadata. The caller must have
// login-only request access; no title, description, file or content is returned.
// A persisted complaint may still refer to a historical version after an update.
func (s *Service) InspectComplaint(ctx context.Context, p Principal, versionID string) (Inspection, error) {
	if !validID(versionID) {
		return Inspection{}, ErrInput
	}
	if e := s.auth(ctx, p, "request", ""); e != nil {
		return Inspection{}, e
	}
	v, e := s.version(ctx, versionID)
	if e != nil {
		return Inspection{}, e
	}
	record, e := s.record(ctx, v.ResourceID)
	if e != nil {
		return Inspection{}, e
	}
	return Inspection{ResourceID: record.ID, VersionID: versionID, SchoolID: record.SchoolID, Owner: record.Owner.Key(), Revision: record.Revision, Visible: record.State == "published" && record.ActiveID == versionID}, nil
}
