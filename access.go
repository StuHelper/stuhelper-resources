package resources

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/StuHelper/stuhelper-resources/sdk"
)

type AccessFactTarget struct {
	ResourceID  string `json:"resource_id"`
	SchoolID    string `json:"school_id"`
	DirectoryID string `json:"directory_id"`
	CategoryID  string `json:"category_id"`
}

type AccessFacts struct {
	Granted   bool
	Purchased bool
	Member    bool
}

type BatchReadTransaction interface {
	RecordsByIDs([]string) (map[string]Record, error)
	VersionsByIDs([]string) (map[string]VersionRecord, error)
	AccessFactsBatch(string, time.Time, []AccessFactTarget) (map[string]AccessFacts, error)
}

func (s *Service) withRequestAuthority() *Service {
	if _, ok := s.deps.Authority.(*requestAuthority); ok {
		return s
	}
	copy := *s
	copy.deps.Authority = &requestAuthority{source: s.deps.Authority, results: map[authorizationKey]error{}}
	return &copy
}

func (s *Service) version(ctx context.Context, id string) (VersionRecord, error) {
	var v VersionRecord
	e := s.repo.Transaction(ctx, func(tx Transaction) error { var e error; v, e = tx.Version(id); return e })
	return v, e
}
func denied(e error) bool { return errors.Is(e, ErrDenied) || errors.Is(e, ErrUnauthenticated) }

func loadSingleAccessFacts(tx Transaction, ownerKey string, r Record, v VersionRecord, now time.Time) (AccessFacts, error) {
	var out AccessFacts
	if ownerKey == "" {
		return out, nil
	}
	if port, ok := tx.(BatchReadTransaction); ok {
		m, err := port.AccessFactsBatch(ownerKey, now, []AccessFactTarget{{
			ResourceID:  r.ID,
			SchoolID:    r.SchoolID,
			DirectoryID: v.Version.Metadata.DirectoryID,
			CategoryID:  v.Version.Metadata.CategoryID,
		}})
		return m[r.ID], err
	}
	if r.State == "published" {
		grant, err := tx.Grant(r.ID, ownerKey)
		if err == nil && !grant.Grant.Revoked && (grant.Grant.ExpiresAt == nil || now.Before(*grant.Grant.ExpiresAt)) {
			out.Granted = true
		} else if err != nil && !errors.Is(err, ErrNotFound) {
			return out, err
		}
	}
	rights, err := tx.Rights(ownerKey, r.ID, r.SchoolID, v.Version.Metadata.DirectoryID, v.Version.Metadata.CategoryID, now)
	if err != nil {
		return out, err
	}
	out.Purchased = rights.Purchased
	out.Member = rights.Member
	return out, nil
}

func (f AccessFacts) permitsDelivery(published bool) bool {
	return f.Purchased || published && (f.Granted || f.Member)
}

func (s *Service) accessFacts(ctx context.Context, p Principal, r Record, v VersionRecord) (AccessFacts, error) {
	var facts AccessFacts
	err := s.repo.Transaction(ctx, func(tx Transaction) error {
		var err error
		facts, err = loadSingleAccessFacts(tx, p.Key(), r, v, s.now())
		return err
	})
	return facts, err
}

// access evaluates download eligibility and returns any rights already read.
// Ordinary unlisting retains purchased delivery only. A safety block denies all.
func (s *Service) access(ctx context.Context, p Principal, r Record, v VersionRecord, facts *AccessFacts) (*AccessFacts, error) {
	if r.State == "blocked" || v.Version.State == "blocked" {
		return facts, &AccessFailure{Reason: "resource_unavailable"}
	}
	if r.ActiveID == "" || r.ActiveID != v.Version.ID || v.Version.State != "published" || v.ReferenceID == "" {
		return facts, &AccessFailure{Reason: "resource_unavailable"}
	}
	if !p.Valid() {
		return facts, ErrUnauthenticated
	}
	e := s.auth(ctx, p, "manage", r.SchoolID)
	if e == nil {
		return facts, nil
	}
	if !denied(e) {
		return facts, e
	}
	if e = s.auth(ctx, p, "discover", r.SchoolID); e != nil {
		return facts, e
	}
	action := "download.public"
	if v.Version.Metadata.Access == "restricted" {
		action = "download.restricted"
	}
	if e = s.auth(ctx, p, action, r.SchoolID); e != nil {
		return facts, e
	}
	if r.State == "published" && v.Version.Metadata.Access == "public" {
		return facts, nil
	}
	if facts == nil {
		loaded, err := s.accessFacts(ctx, p, r, v)
		if err != nil {
			return nil, err
		}
		facts = &loaded
	}
	if facts.permitsDelivery(r.State == "published") {
		return facts, nil
	}
	return facts, &AccessFailure{Reason: "requirements_missing", Missing: []string{"resource_entitlement"}}
}

func (s *Service) Get(ctx context.Context, p Principal, id string) (Resource, error) {
	if !validID(id) {
		return Resource{}, ErrInput
	}
	s = s.withRequestAuthority()
	var r Record
	var activeV, proposalV *VersionRecord
	usePublishedCache := false
	err := s.repo.Transaction(ctx, func(tx Transaction) error {
		var e error
		r, e = tx.Record(id)
		if e != nil {
			return e
		}
		if r.ActiveID != "" {
			if s.caches != nil && r.State == "published" && r.ProposalID == "" {
				usePublishedCache = true
			} else {
				v, e := tx.Version(r.ActiveID)
				if e != nil {
					return e
				}
				activeV = &v
			}
		}
		if r.ProposalID != "" {
			if activeV != nil && r.ProposalID == activeV.Version.ID {
				cp := *activeV
				proposalV = &cp
			} else {
				v, e := tx.Version(r.ProposalID)
				if e != nil {
					return e
				}
				proposalV = &v
			}
		}
		return nil
	})
	if err != nil {
		return Resource{}, err
	}
	if usePublishedCache {
		// Load immutable published versions outside the request transaction so
		// ReadThroughCache's detached singleflight loader owns its own tx lifetime.
		v, err := s.caches.publishedVersions.Get(ctx, r.ActiveID, func(loadCtx context.Context) (VersionRecord, error) {
			var loaded VersionRecord
			txErr := s.repo.Transaction(loadCtx, func(tx Transaction) error {
				var e error
				loaded, e = tx.Version(r.ActiveID)
				return e
			})
			return loaded, txErr
		})
		if err != nil {
			return Resource{}, err
		}
		activeV = &v
	}
	return s.evaluatePreloadedRecord(ctx, p, r, activeV, proposalV, nil, nil, false, true)
}
func populateAdminOperation(tx Transaction, r Record, out *Resource) error {
	if out.OperationErrorCode == ErrPublicationFailed.Error() {
		return nil
	}
	cleanup, err := tx.FailedCleanupJob(r.ID)
	if err == nil {
		out.OperationState = cleanup.State
		out.OperationErrorCode = cleanup.ErrorCode
		return nil
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	if out.Proposal == nil || (out.Proposal.State != "pending" && out.Proposal.State != "preparing") {
		return nil
	}
	kind := "review"
	if out.Proposal.State == "preparing" {
		kind = "publish"
	}
	jobID := hash([]string{kind, r.ID, out.Proposal.ID, "", ""})
	if kind == "publish" {
		v, err := tx.Version(out.Proposal.ID)
		if err != nil {
			return err
		}
		jobID = publicationJobID(r.ID, v)
	}
	job, err := tx.Job(jobID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if job.State == "pending" || job.State == "working" || job.State == "failed" {
		out.OperationState = job.State
		if job.ErrorCode == "resources_dependency_pending" || job.ErrorCode == "resources_dependency_failed" {
			out.OperationErrorCode = job.ErrorCode
		}
	}
	return nil
}

func (s *Service) getRecordWithEntitlement(ctx context.Context, p Principal, r Record, entitledPurchaser bool) (Resource, error) {
	var activeV, proposalV *VersionRecord
	err := s.repo.Transaction(ctx, func(tx Transaction) error {
		if r.ActiveID != "" {
			v, e := tx.Version(r.ActiveID)
			if e != nil {
				return e
			}
			activeV = &v
		}
		if r.ProposalID != "" {
			if activeV != nil && r.ProposalID == activeV.Version.ID {
				cp := *activeV
				proposalV = &cp
			} else {
				v, e := tx.Version(r.ProposalID)
				if e != nil {
					return e
				}
				proposalV = &v
			}
		}
		return nil
	})
	if err != nil {
		return Resource{}, err
	}
	return s.evaluatePreloadedRecord(ctx, p, r, activeV, proposalV, nil, nil, entitledPurchaser, false)
}

func (s *Service) evaluatePreloadedRecord(ctx context.Context, p Principal, r Record, activeV, proposalV *VersionRecord, facts *AccessFacts, closedOwners map[string]bool, entitledPurchaser, detail bool) (Resource, error) {
	var out Resource
	var e error
	isManager := false
	privileged := r.Owner == p && p.Valid()
	if !privileged {
		e = s.auth(ctx, p, "manage", r.SchoolID)
		isManager = e == nil
		privileged = isManager
		if e != nil && !denied(e) {
			return out, e
		}
	} else {
		if s.auth(ctx, p, "manage", r.SchoolID) == nil {
			isManager = true
		}
	}
	if !privileged {
		if e = s.auth(ctx, p, "discover", r.SchoolID); e != nil {
			return out, e
		}
		if r.State != "published" && r.State != "unlisted" {
			return out, ErrNotFound
		}
	}
	out = Resource{ID: r.ID, Revision: r.Revision, State: r.State, ClosedUploader: r.ClosedUploader, Owned: r.Owner == p}
	if activeV != nil {
		out.Current = publishedVersionView(activeV.Version)
	}
	if privileged && proposalV != nil {
		ver := proposalV.Version
		out.Proposal = &ver
		if proposalV.PublicationOutcome == publicationFailed {
			out.OperationState = "failed"
			out.OperationErrorCode = ErrPublicationFailed.Error()
		}
	}
	needJob := isManager && (detail || out.Proposal != nil && (out.Proposal.State == "pending" || out.Proposal.State == "preparing"))
	if r.ClosedUploader != "" || closedOwners != nil && closedOwners[r.Owner.Key()] {
		clearClosedAttribution(&out)
	}
	if (hasInstructor(&out) && closedOwners == nil) || needJob {
		if err := s.repo.Transaction(ctx, func(tx Transaction) error {
			if needJob {
				if err := populateAdminOperation(tx, r, &out); err != nil {
					return err
				}
			}
			if closedOwners == nil {
				return redactClosedInstructor(tx, r.Owner, &out)
			}
			return nil
		}); err != nil {
			return Resource{}, err
		}
	}
	if activeV == nil {
		out.AccessReason = "not_published"
		return out, nil
	}
	facts, e = s.access(ctx, p, r, *activeV, facts)
	if e != nil && !denied(e) && !privileged {
		return Resource{}, e
	}
	applyDownloadAccess(&out, e)
	if out.DownloadAllowed {
		out.AvailableMethods = []string{"download"}
		out.UnlockReason = "already_accessible"
	} else {
		decision, err := s.unlockEligibilityFor(ctx, p, r, *activeV, facts, e)
		if err == nil {
			out.UnlockReason = decision.Reason
			if decision.Eligible {
				out.AvailableMethods = []string{"purchase"}
			}
		} else {
			out.UnlockReason = "service_unavailable"
		}
	}
	// Unlisted content is visible only to its owner, administrators or current purchasers.
	if r.State == "unlisted" && !privileged && !out.DownloadAllowed && !entitledPurchaser {
		return Resource{}, ErrNotFound
	}
	return out, nil
}

func applyDownloadAccess(out *Resource, err error) {
	out.DownloadAllowed = err == nil
	out.MissingConditions = nil
	out.UnavailableConditions = nil
	out.RuleVersion = ""
	switch {
	case err == nil:
		out.AccessReason = "allowed"
	case denied(err):
		out.AccessReason = "permission_denied"
	default:
		out.AccessReason = "service_unavailable"
	}
	var failure *AccessFailure
	if errors.As(err, &failure) {
		if denied(err) {
			out.AccessReason = failure.Reason
		}
		out.MissingConditions = failure.Missing
		out.UnavailableConditions = failure.Unavailable
		out.RuleVersion = failure.RuleVersion
	}
}

// A receipt preserves the mutation's revision and proposal. Its download
// decision is live and applies only to the publication shown in the receipt.
func (s *Service) completeResourceAccess(ctx context.Context, p Principal, out any) {
	view, ok := out.(*Resource)
	if !ok {
		return
	}
	if view.Current == nil {
		view.AccessReason = "not_published"
		return
	}
	var record Record
	var active VersionRecord
	err := s.repo.Transaction(ctx, func(tx Transaction) error {
		var err error
		record, err = tx.Record(view.ID)
		if err != nil {
			return err
		}
		if record.ActiveID != view.Current.ID {
			return &AccessFailure{Reason: "resource_unavailable"}
		}
		active, err = tx.Version(record.ActiveID)
		return err
	})
	if errors.Is(err, ErrNotFound) {
		err = &AccessFailure{Reason: "resource_unavailable"}
	}
	if err == nil {
		_, err = s.access(ctx, p, record, active, nil)
	}
	applyDownloadAccess(view, err)
}

func (s *Service) List(ctx context.Context, p Principal, f Filter, mine, admin bool) (Page, error) {
	// Reuse only this request's school/action decisions. Every subsequent request
	// starts with current facts; per-resource grants and state remain independent.
	s = s.withRequestAuthority()
	out := Page{Items: []Resource{}}
	if f.Limit < 1 || f.Limit > 100 || !optionalID(f.SchoolID) || !optionalID(f.CourseID) || !optionalID(f.CategoryID) || !optionalID(f.DirectoryID) || !text(f.Query, 200) || validBrowseFilters(f) != nil || validAdminFilters(f, admin) != nil {
		return out, ErrInput
	}
	if mine && admin {
		return out, ErrInput
	}
	f.OwnerKey = ""
	f.IncludeUnpublished = false
	if mine {
		if !p.Valid() {
			return out, ErrUnauthenticated
		}
		f.OwnerKey = p.Key()
		f.IncludeUnpublished = true
	}
	if admin {
		if !validID(f.SchoolID) {
			return out, ErrInput
		}
		if e := s.auth(ctx, p, "manage", f.SchoolID); e != nil {
			return out, e
		}
		f.IncludeUnpublished = true
	}
	if !mine && !admin {
		if !validID(f.SchoolID) {
			return out, ErrInput
		}
		if e := s.auth(ctx, p, "discover", f.SchoolID); e != nil {
			return out, e
		}
	}
	var publicCursor listCursor[string]
	var cursorScope string
	public := !mine && !admin
	if public {
		if f.Sort == "" {
			f.Sort = "id"
		}
		cursorScope = "resources.list.v1:" + p.Key() + ":" + browseScope(f)
		var err error
		publicCursor, err = openListCursor[string](ctx, s.repo, cursorScope, f.After)
		if err != nil {
			return out, err
		}
		f.After = publicCursor.Position
	}
	if e := prepareBrowse(&f); e != nil {
		return out, e
	}
	if !mine {
		if e := s.validateFilterAssociations(ctx, Associations{SchoolID: f.SchoolID, TermID: f.TermID, TeacherID: f.TeacherID}); e != nil {
			return out, e
		}
	}
	f.CourseIDs = nil
	if f.CourseID != "" {
		// Older embedders keep their existing literal-ID list behavior. New
		// hosts provide the batch port, shared with the counts endpoint.
		if _, ok := s.deps.Catalog.(CourseCountCatalog); ok && !mine {
			refs, e := s.courseReferences(ctx, p, f.SchoolID, []string{f.CourseID})
			if e != nil {
				return out, e
			}
			f.CourseIDs = refs[f.CourseID]
		}
	}
	var records []Record
	e := s.repo.Transaction(ctx, func(tx Transaction) error {
		if len(f.Attributes) > 0 {
			if f.CategoryID == "" {
				return ErrInput
			}
			category, e := tx.Category(f.CategoryID, 0)
			if e != nil {
				return e
			}
			if e = ValidateAttributes(category, f.Attributes, true); e != nil {
				return e
			}
		}
		port, ok := tx.(BrowseTransaction)
		if !ok {
			return ErrUnavailable
		}
		var e error
		records, out.Total, e = port.Browse(f)
		return e
	})
	if e != nil {
		return out, e
	}
	more := len(records) > f.Limit
	if more {
		records = records[:f.Limit]
	}
	if len(records) > 0 {
		items, err := s.hydrateRecords(ctx, p, records, false)
		if err != nil {
			return Page{}, err
		}
		out.Items = items
	}
	if more && (!public || publicCursor.Page+1 < maxListPages) {
		out.NextCursor, e = encodeBrowseCursor(f, records[len(records)-1])
		if e != nil {
			return Page{}, e
		}
		if public {
			out.NextCursor, e = sealListCursor(ctx, s.repo, cursorScope, listCursor[string]{Position: out.NextCursor, Page: publicCursor.Page + 1})
			if e != nil {
				return Page{}, e
			}
		}
	}
	return out, nil
}

func (s *Service) hydrateRecords(ctx context.Context, p Principal, records []Record, entitled bool) ([]Resource, error) {
	var versions map[string]VersionRecord
	var closedOwners map[string]bool
	var factsMap map[string]AccessFacts
	batched := false
	err := s.repo.Transaction(ctx, func(tx Transaction) error {
		port, ok := tx.(BatchReadTransaction)
		if !ok {
			return nil
		}
		batched = true
		verIDs := make([]string, 0, len(records)*2)
		seenVer := map[string]bool{}
		for _, r := range records {
			for _, vid := range []string{r.ActiveID, r.ProposalID} {
				if vid != "" && !seenVer[vid] {
					seenVer[vid] = true
					verIDs = append(verIDs, vid)
				}
			}
		}
		var e error
		versions, e = port.VersionsByIDs(verIDs)
		if e != nil {
			return e
		}
		if reader, ok := tx.(interface {
			ClosedOwners([]string) (map[string]bool, error)
		}); ok {
			owners := map[string]bool{}
			for _, record := range records {
				if versions[record.ActiveID].Version.VerifiedInstructor || versions[record.ProposalID].Version.VerifiedInstructor {
					owners[record.Owner.Key()] = true
				}
			}
			keys := make([]string, 0, len(owners))
			for key := range owners {
				keys = append(keys, key)
			}
			closedOwners, e = reader.ClosedOwners(keys)
			if e != nil {
				return e
			}
		}
		if p.Valid() {
			targets := make([]AccessFactTarget, 0, len(records))
			for _, r := range records {
				if r.ActiveID == "" {
					continue
				}
				v, ok := versions[r.ActiveID]
				if !ok {
					continue
				}
				if r.State == "published" && v.Version.Metadata.Access == "public" {
					continue
				}
				targets = append(targets, AccessFactTarget{
					ResourceID:  r.ID,
					SchoolID:    r.SchoolID,
					DirectoryID: v.Version.Metadata.DirectoryID,
					CategoryID:  v.Version.Metadata.CategoryID,
				})
			}
			factsMap, e = port.AccessFactsBatch(p.Key(), s.now(), targets)
			if e != nil {
				return e
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]Resource, 0, len(records))
recordsLoop:
	for _, record := range records {
		var v Resource
		var e error
		if !batched {
			v, e = s.getRecordWithEntitlement(ctx, p, record, entitled && record.State == "unlisted")
		} else {
			var activePtr, proposalPtr *VersionRecord
			var factsPtr *AccessFacts
			if record.ActiveID != "" {
				av, ok := versions[record.ActiveID]
				if !ok {
					if entitled {
						continue recordsLoop
					}
					return nil, ErrNotFound
				}
				activePtr = &av
				f := factsMap[record.ID]
				factsPtr = &f
			}
			if record.ProposalID != "" {
				pv, ok := versions[record.ProposalID]
				if !ok {
					if entitled {
						continue recordsLoop
					}
					return nil, ErrNotFound
				}
				proposalPtr = &pv
			}
			v, e = s.evaluatePreloadedRecord(ctx, p, record, activePtr, proposalPtr, factsPtr, closedOwners, entitled && record.State == "unlisted" && factsMap[record.ID].Purchased, false)
		}
		if errors.Is(e, ErrNotFound) || denied(e) {
			continue
		}
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, nil
}

type schoolSelection struct {
	files    []Selection
	schoolID string
}

func (v VersionRecord) selections(resourceID string) ([]Selection, error) {
	out := make([]Selection, 0, len(v.Version.attachments()))
	for _, file := range v.Version.attachments() {
		ref := v.referenceFor(file.VersionID)
		if ref == "" {
			return nil, ErrUnavailable
		}
		out = append(out, Selection{ResourceID: resourceID, VersionID: v.Version.ID, ReferenceID: ref, File: file})
	}
	if len(out) == 0 {
		return nil, ErrUnavailable
	}
	return out, nil
}

func (s *Service) selectBatch(ctx context.Context, p Principal, ids []string) (map[string]schoolSelection, map[string]error, error) {
	s = s.withRequestAuthority()
	selections := make(map[string]schoolSelection, len(ids))
	itemErrs := make(map[string]error, len(ids))
	const chunkSize = 200
	for start := 0; start < len(ids); start += chunkSize {
		end := min(start+chunkSize, len(ids))
		chunk := ids[start:end]
		var records map[string]Record
		var versions map[string]VersionRecord
		var factsMap map[string]AccessFacts
		batched := false
		err := s.repo.Transaction(ctx, func(tx Transaction) error {
			port, ok := tx.(BatchReadTransaction)
			if !ok {
				return nil
			}
			batched = true
			var e error
			records, e = port.RecordsByIDs(chunk)
			if e != nil {
				return e
			}
			verIDs := make([]string, 0, len(records))
			seenVer := map[string]bool{}
			for _, rec := range records {
				if rec.ActiveID != "" && !seenVer[rec.ActiveID] {
					seenVer[rec.ActiveID] = true
					verIDs = append(verIDs, rec.ActiveID)
				}
			}
			versions, e = port.VersionsByIDs(verIDs)
			if e != nil {
				return e
			}
			if p.Valid() {
				targets := make([]AccessFactTarget, 0, len(records))
				for _, rec := range records {
					if rec.ActiveID == "" {
						continue
					}
					v, ok := versions[rec.ActiveID]
					if !ok || (rec.State == "published" && v.Version.Metadata.Access == "public") {
						continue
					}
					targets = append(targets, AccessFactTarget{
						ResourceID:  rec.ID,
						SchoolID:    rec.SchoolID,
						DirectoryID: v.Version.Metadata.DirectoryID,
						CategoryID:  v.Version.Metadata.CategoryID,
					})
				}
				factsMap, e = port.AccessFactsBatch(p.Key(), s.now(), targets)
				if e != nil {
					return e
				}
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		for _, id := range chunk {
			if !batched {
				sel, e := s.selectionWithSchool(ctx, p, id, true)
				if e != nil {
					itemErrs[id] = e
				} else {
					selections[id] = sel
				}
				continue
			}
			rec, ok := records[id]
			if !ok {
				itemErrs[id] = ErrNotFound
				continue
			}
			if e := s.auth(ctx, p, "package", rec.SchoolID); e != nil {
				itemErrs[id] = e
				continue
			}
			if rec.ActiveID == "" {
				itemErrs[id] = ErrDenied
				continue
			}
			ver, ok := versions[rec.ActiveID]
			if !ok {
				itemErrs[id] = ErrNotFound
				continue
			}
			f := factsMap[rec.ID]
			if _, e := s.access(ctx, p, rec, ver, &f); e != nil {
				itemErrs[id] = e
				continue
			}
			files, e := ver.selections(rec.ID)
			if e != nil {
				itemErrs[id] = e
				continue
			}
			selections[id] = schoolSelection{files: files, schoolID: rec.SchoolID}
		}
	}
	return selections, itemErrs, nil
}

func (s *Service) selection(ctx context.Context, p Principal, id string) (Selection, error) {
	sel, err := s.selectionWithSchool(ctx, p, id, false)
	if err != nil {
		return Selection{}, err
	}
	return sel.files[0], nil
}
func (s *Service) selectionWithSchool(ctx context.Context, p Principal, id string, forPackage bool) (schoolSelection, error) {
	var out schoolSelection
	if !validID(id) {
		return out, ErrInput
	}
	var r Record
	var v VersionRecord
	err := s.repo.Transaction(ctx, func(tx Transaction) error {
		var e error
		r, e = tx.Record(id)
		if e != nil {
			return e
		}
		if r.ActiveID == "" {
			return nil
		}
		v, e = tx.Version(r.ActiveID)
		if e != nil {
			return e
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	if forPackage {
		if e := s.auth(ctx, p, "package", r.SchoolID); e != nil {
			return out, e
		}
	}
	if r.ActiveID == "" {
		return out, ErrDenied
	}
	if _, e := s.access(ctx, p, r, v, nil); e != nil {
		return out, e
	}
	files, err := v.selections(r.ID)
	return schoolSelection{files: files, schoolID: r.SchoolID}, err
}

var errRangeStop = errors.New("range_complete")

type slicingWriter struct {
	w       io.Writer
	skip    int64
	remain  int64
	written int64
	stop    func()
}

func (s *slicingWriter) Write(p []byte) (int, error) {
	total := len(p)
	if s.skip > 0 {
		if int64(len(p)) <= s.skip {
			s.skip -= int64(len(p))
			return total, nil
		}
		p = p[s.skip:]
		s.skip = 0
	}
	if s.remain <= 0 {
		if s.stop != nil {
			s.stop()
		}
		return 0, errRangeStop
	}
	take := p
	done := false
	if int64(len(take)) >= s.remain {
		take = take[:s.remain]
		done = true
	}
	n, err := s.w.Write(take)
	s.written += int64(n)
	s.remain -= int64(n)
	if err != nil {
		return n, err
	}
	if done {
		if s.stop != nil {
			s.stop()
		}
		if len(take) == len(p) {
			return total, nil
		}
		return 0, errRangeStop
	}
	return total, nil
}

func (s *Service) StreamDownload(ctx context.Context, p Principal, id string, open func(File) io.Writer) error {
	return s.StreamDownloadRange(ctx, p, id, func(f File) (io.Writer, *ByteRange) { return open(f), nil })
}

// StreamDownloadRange authorizes one selection and uses it for both response
// metadata and transfer. A nil writer completes a conditional request.
func (s *Service) StreamDownloadRange(ctx context.Context, p Principal, id string, open func(File) (io.Writer, *ByteRange)) error {
	return s.StreamFileRange(ctx, p, id, "", open)
}

// StreamFileRange selects an attachment after checking access to the current
// publication. An empty file ID preserves the first-file response.
func (s *Service) StreamFileRange(ctx context.Context, p Principal, id, fileID string, open func(File) (io.Writer, *ByteRange)) error {
	if !validID(id) || !optionalID(fileID) {
		return ErrInput
	}
	s = s.withRequestAuthority()
	var r Record
	var activeV *VersionRecord
	err := s.repo.Transaction(ctx, func(tx Transaction) error {
		var e error
		r, e = tx.Record(id)
		if e != nil {
			return e
		}
		if r.ActiveID != "" {
			v, e := tx.Version(r.ActiveID)
			if e != nil {
				return e
			}
			activeV = &v
		}
		return nil
	})
	if err != nil {
		return err
	}
	privileged := r.Owner == p && p.Valid()
	if !privileged {
		e := s.auth(ctx, p, "manage", r.SchoolID)
		privileged = e == nil
		if e != nil && !denied(e) {
			return e
		}
	}
	if !privileged {
		if e := s.auth(ctx, p, "discover", r.SchoolID); e != nil {
			return e
		}
		if r.State != "published" && r.State != "unlisted" {
			return ErrNotFound
		}
	}
	if activeV == nil || activeV.Version.File == nil {
		return &AccessFailure{Reason: "resource_unavailable"}
	}
	if _, e := s.access(ctx, p, r, *activeV, nil); e != nil {
		if r.State == "unlisted" && !privileged && denied(e) {
			return ErrNotFound
		}
		var detail *AccessFailure
		if denied(e) && !errors.As(e, &detail) {
			return &AccessFailure{Reason: "permission_denied"}
		}
		return e
	}
	f, ok := activeV.Version.Attachment(fileID)
	if !ok {
		return ErrNotFound
	}
	ref := activeV.referenceFor(f.VersionID)
	if ref == "" {
		return ErrUnavailable
	}
	w, br := open(f)
	if w == nil {
		return nil
	}
	if br != nil {
		return s.transferRange(ctx, p, ref, f.Size, *br, w)
	}
	return s.withStreamIdleTimeout(ctx, w, func(work context.Context, out io.Writer) error {
		return s.deps.Files.Download(work, p, ref, out)
	})
}

func (s *Service) Download(ctx context.Context, p Principal, id string, w io.Writer) (File, error) {
	s = s.withRequestAuthority()
	selected, e := s.selection(ctx, p, id)
	if e != nil {
		return File{}, e
	}
	e = s.withStreamIdleTimeout(ctx, w, func(streamCtx context.Context, out io.Writer) error {
		return s.deps.Files.Download(streamCtx, p, selected.ReferenceID, out)
	})
	return selected.File, e
}
func (s *Service) DownloadRange(ctx context.Context, p Principal, id string, br ByteRange, w io.Writer) (File, error) {
	if br.Offset < 0 || br.Length < 1 {
		return File{}, ErrInput
	}
	selected, e := s.selection(ctx, p, id)
	if e != nil {
		return File{}, e
	}
	return selected.File, s.transferRange(ctx, p, selected.ReferenceID, selected.File.Size, br, w)
}

func (s *Service) transferRange(ctx context.Context, p Principal, ref string, size int64, br ByteRange, w io.Writer) error {
	if br.Offset < 0 || br.Length < 1 || br.Offset >= size || br.Length > size-br.Offset {
		return ErrInput
	}
	return s.withStreamIdleTimeout(ctx, w, func(work context.Context, out io.Writer) error {
		if rf, ok := s.deps.Files.(RangeFiles); ok {
			limited := &slicingWriter{w: out, remain: br.Length}
			err := rf.DownloadRange(work, p, ref, br, limited)
			if err == nil && limited.written != br.Length {
				return ErrUnavailable
			}
			return err
		}
		stream, stop := context.WithCancel(work)
		defer stop()
		sliced := &slicingWriter{w: out, skip: br.Offset, remain: br.Length, stop: stop}
		err := s.deps.Files.Download(stream, p, ref, sliced)
		if sliced.written == br.Length && (err == nil || errors.Is(err, errRangeStop) || errors.Is(err, context.Canceled)) {
			return nil
		}
		if err == nil {
			return ErrUnavailable
		}
		return err
	})
}
func (s *Service) SetState(ctx context.Context, p Principal, id, key string, in StateChange) (Resource, error) {
	var out Resource
	if !p.Valid() {
		return out, ErrUnauthenticated
	}
	if !validID(id) || !validID(key) || in.Revision < 1 || in.State != "published" && in.State != "unlisted" && in.State != "blocked" {
		return out, ErrInput
	}
	r, e := s.record(ctx, id)
	if e != nil {
		return out, e
	}
	budget := mutationBudget{exemptOps: in.State == "blocked" || in.State == "unlisted"}
	e = s.mutationWithBudget(ctx, p, "manage", r.SchoolID, key, id, in, &budget, func(tx Transaction) (any, error) {
		if e := tx.Lock("resource:" + id); e != nil {
			return nil, e
		}
		r, e := tx.Record(id)
		if e != nil {
			return nil, e
		}
		if r.Revision != in.Revision {
			return nil, ErrConflict
		}
		if in.State != "blocked" && r.ActiveID == "" && (r.State != "blocked" || r.ProposalID == "") {
			return nil, ErrConflict
		}
		if err := s.changeState(tx, &r, in.State); err != nil {
			return nil, err
		}
		r.Revision++
		if e = tx.SaveRecord(r); e != nil {
			return nil, e
		}
		return ownerView(tx, r, p)
	}, &out)
	return out, e
}
func (s *Service) PutGrant(ctx context.Context, p Principal, id, grantID, key string, in GrantWrite) (Grant, error) {
	var out Grant
	if !p.Valid() {
		return out, ErrUnauthenticated
	}
	if !validID(id) || !validID(grantID) || !validID(key) || in.Revision < 0 || in.ExpiresAt != nil && !in.ExpiresAt.After(s.now()) {
		return out, ErrInput
	}
	if _, err := ParsePrincipalKey(in.SubjectKey); err != nil {
		return out, ErrInput
	}
	r, e := s.record(ctx, id)
	if e != nil {
		return out, e
	}
	budget := mutationBudget{exemptOps: in.Revoked && in.Revision > 0}
	e = s.mutationWithBudget(ctx, p, "grants.manage", r.SchoolID, key, id+":"+grantID, in, &budget, func(tx Transaction) (any, error) {
		if e := tx.Lock("grant:" + id + ":" + in.SubjectKey); e != nil {
			return nil, e
		}
		old, e := tx.GrantByID(grantID)
		if errors.Is(e, ErrNotFound) {
			if in.Revision != 0 {
				return nil, ErrConflict
			}
		} else if e != nil {
			return nil, e
		} else if old.ResourceID != id || old.SubjectKey != in.SubjectKey || old.Grant.Revision != in.Revision {
			return nil, ErrConflict
		}
		// A new key for an already revoked grant is an ordinary update.
		budget.exemptOps = budget.exemptOps && !old.Grant.Revoked
		out = Grant{SubjectKey: in.SubjectKey, ID: grantID, Revision: in.Revision + 1, ExpiresAt: in.ExpiresAt, Revoked: in.Revoked}
		if e = tx.SaveGrant(GrantRecord{Grant: out, ResourceID: id, SubjectKey: in.SubjectKey}); e != nil {
			return nil, e
		}
		return out, nil
	}, &out)
	return out, e
}
func (s *Service) Grants(ctx context.Context, p Principal, id string, n int, after string) (GrantPage, error) {
	out := GrantPage{Items: []Grant{}}
	if n < 1 || n > 100 || !optionalID(after) {
		return out, ErrInput
	}
	r, e := s.record(ctx, id)
	if e != nil {
		return out, e
	}
	if e = s.auth(ctx, p, "grants.manage", r.SchoolID); e != nil {
		return out, e
	}
	e = s.repo.Transaction(ctx, func(tx Transaction) error {
		gs, e := tx.Grants(id, n, after)
		if e != nil {
			return e
		}
		for _, g := range gs {
			g.Grant.SubjectKey = g.SubjectKey
			out.Items = append(out.Items, g.Grant)
		}
		return nil
	})
	if e != nil {
		return GrantPage{}, e
	}
	if e = s.addGrantSubjects(ctx, p, r.SchoolID, out.Items); e != nil {
		return GrantPage{}, e
	}
	if len(out.Items) == n {
		out.NextCursor = out.Items[n-1].ID
	}
	return out, nil
}

// requestCreation keeps the resource revision for the event while encoding
// exactly the public receipt in the idempotency record.
type requestCreation struct {
	RequestReceipt
	resourceRevision int64
}

func (s *Service) CreateRequest(ctx context.Context, p Principal, id, key string, in Request) (RequestReceipt, error) {
	var out RequestReceipt
	if !p.Valid() {
		return out, ErrUnauthenticated
	}
	if !validID(id) || !validID(key) || !text(in.Reason, 2000) || strings.TrimSpace(in.Reason) == "" || !text(in.Contact, 500) || len(in.Evidence) > 4 {
		return out, ErrInput
	}
	for _, evidence := range in.Evidence {
		if !text(evidence, 2000) || strings.TrimSpace(evidence) == "" {
			return out, ErrInput
		}
	}
	if in.Kind == "appeal" && !validID(in.PreviousTaskID) || in.Kind != "appeal" && in.PreviousTaskID != "" {
		return out, ErrInput
	}
	if in.Kind != "withdrawal" && in.Kind != "appeal" && in.Kind != "complaint" {
		return out, ErrInput
	}
	complaint := in.Kind == "complaint"
	if complaint && (!sdk.ViolationCategory(in.Category).Valid() || strings.TrimSpace(in.Contact) == "" || len(in.Evidence) == 0) || !complaint && in.Category != "" {
		return out, ErrInput
	}
	r, e := s.record(ctx, id)
	if e != nil {
		return out, e
	}
	if !complaint && r.Owner != p {
		return out, ErrDenied
	}
	e = s.mutationWithBudget(ctx, p, "request", r.SchoolID, key, id, in, &mutationBudget{addJob: true}, func(tx Transaction) (any, error) {
		if complaint {
			limiter, ok := tx.(interface{ LimitSubmission(string, time.Time) error })
			if !ok {
				return nil, ErrUnavailable
			}
			if err := limiter.LimitSubmission(p.Key(), s.now()); err != nil {
				return nil, err
			}
		}
		if e := tx.Lock("resource:" + id); e != nil {
			return nil, e
		}
		latest, e := tx.Record(id)
		if e != nil {
			return nil, e
		}
		if !complaint && latest.Owner != p {
			return nil, ErrDenied
		}
		versionID := latest.ActiveID
		if in.Kind == "appeal" && latest.ProposalID != "" {
			proposal, err := tx.Version(latest.ProposalID)
			if err != nil {
				return nil, err
			}
			if proposal.Version.State == "rejected" && proposal.ModerationTaskID == in.PreviousTaskID {
				versionID = proposal.Version.ID
			}
		}
		if versionID == "" {
			versionID = latest.ProposalID
		}
		if versionID == "" {
			return nil, ErrConflict
		}
		out = RequestReceipt{ID: newID(), State: "pending", Kind: in.Kind, Category: in.Category, CreatedAt: s.now()}
		if !complaint {
			version, e := tx.Version(versionID)
			if e != nil {
				return nil, e
			}
			out.ResourceID = id
			out.ResourceTitle = version.Version.Metadata.Title
		}
		if e := tx.SaveRequest(RequestRecord{Receipt: out, ResourceID: id, VersionID: versionID, Reporter: p, Request: in}); e != nil {
			return nil, e
		}
		if e := s.queue(tx, "request", id, "", out.ID, ""); e != nil {
			return nil, e
		}
		return requestCreation{RequestReceipt: out, resourceRevision: latest.Revision}, nil
	}, &out)
	return out, e
}

type authorizationKey struct {
	Principal     Principal
	Action, Scope string
}
type requestAuthority struct {
	mu      sync.Mutex
	source  Authority
	results map[authorizationKey]error
}

func (a *requestAuthority) Check(ctx context.Context, p Principal, action, scope string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := authorizationKey{p, action, scope}
	a.mu.Lock()
	if err, ok := a.results[key]; ok {
		a.mu.Unlock()
		return err
	}
	a.mu.Unlock()
	err := a.source.Check(ctx, p, action, scope)
	a.mu.Lock()
	a.results[key] = err
	a.mu.Unlock()
	return err
}
