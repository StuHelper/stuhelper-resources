package resources

import (
	"context"
	"slices"
)

const maxResourceFiles = 10

func (v Version) attachments() []File {
	if len(v.Files) > 0 {
		return v.Files
	}
	if v.File != nil {
		return []File{*v.File}
	}
	return nil
}

// Attachment selects a member of this version. An empty ID selects the first
// attachment for callers of the original single-file interface.
func (v Version) Attachment(id string) (File, bool) {
	if id == "" && v.File != nil {
		return *v.File, true
	}
	for _, file := range v.attachments() {
		if file.VersionID == id {
			return file, true
		}
	}
	return File{}, false
}

func (v *Version) setAttachments(files []File) {
	v.File = nil
	v.Files = nil
	if len(files) > 0 {
		first := files[0]
		v.File = &first
	}
	if len(files) > 1 {
		v.Files = files
	}
}

func (v *Version) setPrimaryFile(file File) error {
	if len(v.Files) == 0 {
		v.File = &file
		return nil
	}
	for _, other := range v.Files[1:] {
		if other.VersionID == file.VersionID {
			return ErrConflict
		}
	}
	files := slices.Clone(v.Files)
	files[0] = file
	v.setAttachments(files)
	return nil
}

func (v VersionRecord) referenceFor(fileID string) string {
	if v.Version.File != nil && v.Version.File.VersionID == fileID {
		return v.ReferenceID
	}
	return v.FileReferences[fileID]
}

func (v *VersionRecord) rememberReferences(refs map[string]string) {
	for fileID, ref := range refs {
		if v.Version.File != nil && v.Version.File.VersionID == fileID {
			v.ReferenceID = ref
		} else {
			if v.FileReferences == nil {
				v.FileReferences = make(map[string]string)
			}
			v.FileReferences[fileID] = ref
		}
	}
}

// SetFiles saves the ordered attachments with the current version's metadata.
// A completed or in-review version remains immutable and a replacement gets a
// new draft. No version state changes until the full set has been verified.
func (s *Service) SetFiles(ctx context.Context, p Principal, id, key string, in FileSet) (Resource, error) {
	var out Resource
	if !p.Valid() {
		return out, ErrUnauthenticated
	}
	if !validID(id) || !validID(key) || in.Revision < 1 || len(in.MediaVersionIDs) == 0 || len(in.MediaVersionIDs) > maxResourceFiles {
		return out, ErrInput
	}
	seen := make(map[string]bool, len(in.MediaVersionIDs))
	for _, mediaID := range in.MediaVersionIDs {
		if !validID(mediaID) || seen[mediaID] {
			return out, ErrInput
		}
		seen[mediaID] = true
	}
	record, err := s.record(ctx, id)
	if err != nil {
		return out, err
	}
	if record.Owner != p {
		return out, ErrDenied
	}
	if err = s.auth(ctx, p, "upload", record.SchoolID); err != nil {
		return out, err
	}
	if err = s.checkOwnerActive(ctx, p); err != nil {
		return out, err
	}
	if hit, err := s.precheckReplay(ctx, p, "upload", id, key, in, &out); err != nil || hit {
		return out, err
	}
	if record.Revision != in.Revision || record.State == "blocked" {
		return out, ErrConflict
	}
	if in.Submit {
		versionID := record.ProposalID
		if versionID == "" {
			versionID = record.ActiveID
		}
		version, err := s.version(ctx, versionID)
		if err != nil {
			return out, err
		}
		metadata := version.Version.Metadata
		if metadata.Origin.VerifiedInstructor {
			if err := s.verifyInstructor(ctx, p, metadata.Associations); err != nil {
				return out, err
			}
		}
		if err := s.checkReviewPolicy(ctx, metadata); err != nil {
			return out, err
		}
	}
	work, cancel := context.WithTimeout(ctx, s.cfg.OperationTimeout)
	defer cancel()
	evidence := make([]FileEvidence, 0, len(in.MediaVersionIDs))
	for _, mediaID := range in.MediaVersionIDs {
		file, err := s.inspectDraftFile(work, p, record.SchoolID, mediaID)
		if err != nil {
			return out, normalizeDepError(ctx, err)
		}
		evidence = append(evidence, file)
	}
	err = s.mutationWithBudget(ctx, p, "upload", record.SchoolID, key, id, in, &mutationBudget{addJob: in.Submit}, func(tx Transaction) (any, error) {
		return s.saveFileSet(ctx, tx, p, id, in, evidence)
	}, &out)
	return out, err
}

func (s *Service) saveFileSet(ctx context.Context, tx Transaction, p Principal, id string, in FileSet, evidence []FileEvidence) (any, error) {
	if err := checkTxOwnerActive(tx, p); err != nil {
		return nil, err
	}
	if err := tx.Lock("resource:" + id); err != nil {
		return nil, err
	}
	record, err := tx.Record(id)
	if err != nil {
		return nil, err
	}
	if record.Revision != in.Revision || record.State == "blocked" {
		return nil, ErrConflict
	}
	versionID := record.ProposalID
	if versionID == "" {
		versionID = record.ActiveID
	}
	version, err := tx.Version(versionID)
	if err != nil {
		return nil, err
	}
	if err = s.checkAttachmentsPolicy(tx, version.Version, evidence...); err != nil {
		return nil, err
	}
	files := make([]File, 0, len(evidence))
	for _, file := range evidence {
		if file.Access != version.Version.Metadata.Access {
			return nil, ErrConflict
		}
		files = append(files, file.File)
	}
	metadata := version.Version.Metadata
	if metadata.Origin, err = s.bindCurrentConsent(ctx, metadata.Origin); err != nil {
		return nil, err
	}
	if slices.Equal(files, version.Version.attachments()) && (!in.Submit || version.Version.State != "draft") {
		return ownerView(tx, record, p)
	}
	if in.Submit {
		maxTags, err := s.maxTagsPerItem(ctx)
		if err != nil {
			return nil, err
		}
		if len(metadata.Tags) > maxTags {
			return nil, ErrInput
		}
		if _, err = currentCategory(tx, metadata); err != nil {
			return nil, err
		}
		if err = validateDirectory(tx, metadata); err != nil {
			return nil, err
		}
	}
	if version.Version.State != "draft" {
		if versionID == record.ProposalID {
			if err = s.supersedeProposal(tx, record, version); err != nil {
				return nil, err
			}
		}
		version = VersionRecord{ResourceID: id, Version: Version{
			ID: newID(), Number: record.NextVersion, CreatedAt: s.now(),
			State: "draft", Category: version.Version.Category,
		}}
		record.NextVersion++
	}
	version.Version.Metadata = metadata
	version.Version.setAttachments(files)
	version.FileOwner = p
	version.RetainAttachments = true
	if in.Submit {
		version.Version.VerifiedInstructor = metadata.Origin.VerifiedInstructor
		version.Version.State = "pending"
		now := s.now()
		version.Version.SubmittedAt = &now
	}
	record.ProposalID = version.Version.ID
	record.Revision++
	if err = tx.SaveVersion(version); err != nil {
		return nil, err
	}
	if err = tx.SaveRecord(record); err != nil {
		return nil, err
	}
	if in.Submit {
		if err = s.queue(tx, "review", id, version.Version.ID, "", ""); err != nil {
			return nil, err
		}
	}
	return ownerView(tx, record, p)
}
