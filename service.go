package resources

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/StuHelper/stuhelper-platform/policy"
	"github.com/StuHelper/stuhelper-platform/transport"
)

type Service struct {
	repo           Repository
	deps           Dependencies
	cfg            Config
	policies       *policy.Store
	now            func() time.Time
	uploadPurposes map[uploadPurposeKey][]string
	caches         *serviceCaches
}

func New(repo Repository, deps Dependencies, cfg Config) (*Service, error) {
	if repo == nil || deps.Authority == nil || deps.Catalog == nil || deps.Files == nil || deps.Moderation == nil || (deps.TermsSource == nil && !validTerms(cfg.Terms)) || len(cfg.UploadProfiles) > 100 || cfg.MaxDirectoryDepth < 1 || cfg.MaxDirectoryDepth > 16 || cfg.MaxRecords < 1 || cfg.MaxRecords > 1000000 || cfg.MaxOperations < 1 || cfg.MaxOperations > 10000000 || cfg.MaxJobs < 1 || cfg.MaxJobs > 100000 || cfg.OperationTimeout < time.Second || cfg.OperationTimeout > time.Minute || cfg.Lease < 2*cfg.OperationTimeout || cfg.Lease > 10*time.Minute || cfg.MaxAttempts < 1 || cfg.MaxAttempts > 10 {
		return nil, ErrInput
	}
	purposes, err := purposeCandidates(cfg.UploadProfiles, cfg.UploadPurposeAlternates)
	if err != nil {
		return nil, err
	}
	cfg.UploadProfiles = slices.Clone(cfg.UploadProfiles)
	cfg.AllowedTypes = slices.Clone(cfg.AllowedTypes)
	cfg.UploadPolicyLimits = cfg.policyCeilings()
	if !cfg.UploadPolicyLimits.valid() || !cfg.initialUploadPolicy().valid(cfg.UploadPolicyLimits) || cfg.PackageTTL < time.Minute || cfg.PackageTTL > time.Hour {
		return nil, ErrInput
	}
	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}
	if deps.TermsSource != nil {
		cfg.Terms = Terms{}
	}
	return &Service{repo: repo, deps: deps, cfg: cfg, policies: deps.Policies, uploadPurposes: purposes, caches: newServiceCaches(), now: func() time.Time { return clock().UTC() }}, nil
}

// OperationTimeout bounds stream preflight and a single stalled transfer operation.
func (s *Service) OperationTimeout() time.Duration { return s.cfg.OperationTimeout }

// Capabilities returns startup configuration. CurrentCapabilities resolves the
// active license and the effective upload and download-package limits.
func (s *Service) Capabilities() Capabilities {
	return s.capabilities(s.cfg.Terms, s.cfg.initialUploadPolicy())
}

// CurrentCapabilities resolves the current original-upload license and limits.
func (s *Service) CurrentCapabilities(ctx context.Context) (Capabilities, error) {
	terms, err := s.currentTerms(ctx)
	if err != nil {
		return Capabilities{}, err
	}
	policy, err := s.currentUploadPolicy(ctx)
	if err != nil {
		return Capabilities{}, err
	}
	caps := s.capabilities(terms, policy)
	profiles, err := s.currentUploadProfiles(ctx)
	if err != nil {
		return Capabilities{}, err
	}
	caps.UploadProfiles = append([]UploadProfile{}, profiles...)
	caps.MaxPackageFiles, caps.MaxPackageBytes, err = s.packageAdmissionLimits(ctx, policy)
	if err != nil {
		return Capabilities{}, err
	}
	return caps, nil
}

func (s *Service) capabilities(terms Terms, policy UploadPolicy) Capabilities {
	return Capabilities{UploadProfiles: append([]UploadProfile{}, s.cfg.UploadProfiles...), Terms: terms, AllowedTypes: policy.AllowedTypes, MaxFileSize: policy.MaxFileSize, MaxResourceFiles: maxResourceFiles, MaxPackageBytes: policy.MaxPackageBytes, MaxPackageFiles: policy.MaxPackageFiles, PurchaseAvailable: true}
}
func (s *Service) Ready(ctx context.Context) error {
	port, ok := s.repo.(OperationalReader)
	if !ok {
		return ErrUnavailable
	}
	work, cancel := context.WithTimeout(ctx, s.cfg.OperationTimeout)
	defer cancel()
	return port.Ready(work)
}
func (s *Service) OperationalStats(ctx context.Context) (OperationalStats, error) {
	port, ok := s.repo.(OperationalReader)
	if !ok {
		return OperationalStats{}, ErrUnavailable
	}
	work, cancel := context.WithTimeout(ctx, s.cfg.OperationTimeout)
	defer cancel()
	stats, err := port.OperationalStats(work, s.now())
	if err != nil {
		return OperationalStats{}, err
	}
	stats.MaxRecords = s.cfg.MaxRecords
	stats.MaxOperations = s.cfg.MaxOperations
	stats.MaxJobs = s.cfg.MaxJobs
	if s.cfg.MaxRecords > 0 {
		stats.RecordUtilization = float64(stats.Records) / float64(s.cfg.MaxRecords)
	}
	if s.cfg.MaxOperations > 0 {
		stats.OperationUtilization = float64(stats.Operations) / float64(s.cfg.MaxOperations)
	}
	if s.cfg.MaxJobs > 0 {
		stats.JobUtilization = float64(stats.ActiveJobs) / float64(s.cfg.MaxJobs)
	}
	return stats, nil
}

type authorizedScopeContextKey struct{}

// WithAuthorizedScope attaches an output slot that receives the authorized
// school/scope checked during a read operation.
func WithAuthorizedScope(ctx context.Context, out *string) context.Context {
	if out == nil {
		return ctx
	}
	return context.WithValue(ctx, authorizedScopeContextKey{}, out)
}

func (s *Service) auth(ctx context.Context, p Principal, action, scope string) error {
	if !p.Valid() && action != "discover" {
		return ErrUnauthenticated
	}
	work, cancel := context.WithTimeout(ctx, s.cfg.OperationTimeout)
	defer cancel()
	err := s.deps.Authority.Check(work, p, action, scope)
	var detail *AccessFailure
	if errors.As(err, &detail) {
		if detail == nil || !detail.valid() {
			return ErrUnavailable
		}
		return &AccessFailure{Reason: detail.Reason, Missing: append([]string{}, detail.Missing...), Unavailable: append([]string{}, detail.Unavailable...), RuleVersion: detail.RuleVersion}
	}
	if err == nil {
		if slot, ok := ctx.Value(authorizedScopeContextKey{}).(*string); ok && slot != nil && scope != "" && *slot == "" {
			*slot = scope
		}
		return nil
	}
	if errors.Is(err, ErrDenied) || errors.Is(err, ErrUnauthenticated) {
		return err
	}
	return ErrUnavailable
}
func (s *Service) record(ctx context.Context, id string) (Record, error) {
	var out Record
	if !validID(id) {
		return out, ErrInput
	}
	err := s.repo.Transaction(ctx, func(tx Transaction) error { var e error; out, e = tx.Record(id); return e })
	return out, err
}

// Replay uses the original result and the owner's current disclosure state.
func decodeReplay(tx Transaction, data []byte, out any) error {
	resource, ok := out.(*Resource)
	if !ok {
		if json.Unmarshal(data, out) != nil {
			return ErrUnavailable
		}
		return nil
	}
	var saved Resource
	if json.Unmarshal(data, &saved) != nil {
		return ErrUnavailable
	}
	if hasInstructor(&saved) {
		record, err := tx.Record(saved.ID)
		switch {
		case errors.Is(err, ErrNotFound):
			clearInstructor(&saved)
		case err != nil:
			return err
		default:
			if err := redactClosedInstructor(tx, record.Owner, &saved); err != nil {
				return err
			}
		}
	}
	*resource = saved
	return nil
}

func (s *Service) precheckReplay(ctx context.Context, p Principal, action, id, key string, input any, out any) (bool, error) {
	operation := hash([]string{p.Key(), action, id, key})
	digest := hash(input)
	hit := false
	err := s.repo.Transaction(ctx, func(tx Transaction) error {
		prior, e := tx.Replay(operation)
		if errors.Is(e, ErrNotFound) {
			return nil
		}
		if e != nil {
			return e
		}
		if prior.Digest != digest {
			return ErrConflict
		}
		if err := decodeReplay(tx, prior.Result, out); err != nil {
			return err
		}
		hit = true
		return nil
	})
	if hit && err == nil {
		s.completeResourceAccess(ctx, p, out)
	}
	return hit, err
}

func eventTargetAndRevision(id string, value any) (string, int64) {
	target := id
	var revision int64 = 1
	switch v := value.(type) {
	case Resource:
		if target == "" {
			target = v.ID
		}
		if v.Revision > 0 {
			revision = v.Revision
		}
	case Category:
		if target == "" {
			target = v.ID
		}
		if v.Revision > 0 {
			revision = v.Revision
		}
	case Directory:
		if target == "" {
			target = v.ID
		}
		if v.Revision > 0 {
			revision = v.Revision
		}
	case Grant:
		if target == "" {
			target = v.ID
		}
		if v.Revision > 0 {
			revision = v.Revision
		}
	case Coverage:
		if target == "" {
			target = v.PlanID
		}
		if v.Revision > 0 {
			revision = v.Revision
		}
	case UploadPolicy:
		revision = v.Revision
	case UploadPurposeView:
		revision = v.Revision
	case Package:
		if target == "" {
			target = v.ID
		}
	case requestCreation:
		revision = v.resourceRevision
	case RequestReceipt:
		if target == "" {
			target = v.ID
		}
	}
	return target, revision
}

type mutationBudget struct {
	exemptOps bool
	addRecord bool
	addJob    bool
}

// pending is one before the mutation and zero once its changes are visible
// to this transaction. The final check runs under the budget lock at commit.
func (s *Service) checkBudget(tx Transaction, b mutationBudget, pending int) error {
	if b.exemptOps && !b.addRecord && !b.addJob {
		return nil
	}
	records, operations, jobs, err := tx.Counts()
	if err != nil {
		return err
	}
	if !b.exemptOps && operations > s.cfg.MaxOperations-pending ||
		b.addRecord && records > s.cfg.MaxRecords-pending ||
		b.addJob && jobs > s.cfg.MaxJobs-pending {
		return ErrCapacity
	}
	return nil
}

func (s *Service) mutation(ctx context.Context, p Principal, action, scope, key, id string, input any, apply func(Transaction) (any, error), out any) error {
	return s.mutationWithBudget(ctx, p, action, scope, key, id, input, &mutationBudget{}, apply, out)
}

func (s *Service) mutationWithBudget(ctx context.Context, p Principal, action, scope, key, id string, input any, budget *mutationBudget, apply func(Transaction) (any, error), out any) error {
	_, err := s.mutationWithReplay(ctx, p, action, scope, scope, key, id, input, budget, apply, out)
	return err
}

func (s *Service) mutationWithReplay(ctx context.Context, p Principal, action, scope, auditSchool, key, id string, input any, budget *mutationBudget, apply func(Transaction) (any, error), out any) (bool, error) {
	if !p.Valid() {
		return false, ErrUnauthenticated
	}
	if !validID(key) {
		return false, ErrInput
	}
	if e := s.auth(ctx, p, action, scope); e != nil {
		return false, e
	}
	operation := hash([]string{p.Key(), action, id, key})
	digest := hash(input)
	replayed := false
	err := s.repo.Transaction(ctx, func(tx Transaction) error {
		if e := tx.Lock("operation:" + operation); e != nil {
			return e
		}
		prior, e := tx.Replay(operation)
		if e == nil {
			if prior.Digest != digest {
				return ErrConflict
			}
			if err := decodeReplay(tx, prior.Result, out); err != nil {
				return err
			}
			replayed = true
			return nil
		}
		if !errors.Is(e, ErrNotFound) {
			return e
		}
		if e = s.checkBudget(tx, *budget, 1); e != nil {
			return e
		}
		value, e := apply(tx)
		if e != nil {
			return e
		}
		data, e := json.Marshal(value)
		if e != nil {
			return ErrUnavailable
		}
		auditTarget, revision := eventTargetAndRevision(id, value)
		if e = tx.Event(Event{ID: operation, Type: "resources." + action + ".v1", ResourceID: auditTarget, SchoolID: auditSchool, Actor: p.Key(), Revision: revision, Time: s.now()}); e != nil {
			return e
		}
		if e = tx.SaveReplay(Replay{Key: operation, Digest: digest, Result: data}); e != nil {
			return e
		}
		// All business writes have finished. Hold the shared quota's exclusive
		// lock only for the final counter read and commit. READ COMMITTED makes
		// the previous holder's committed counters visible after we acquire it.
		if e = tx.Lock("budget"); e != nil {
			return e
		}
		if e = s.checkBudget(tx, *budget, 0); e != nil {
			return e
		}
		if json.Unmarshal(data, out) != nil {
			return ErrUnavailable
		}
		return nil
	})
	if err == nil {
		s.completeResourceAccess(ctx, p, out)
	}
	return replayed, err
}
func (s *Service) PutCategory(ctx context.Context, p Principal, id, key string, input CategoryWrite) (Category, error) {
	var out Category
	if !validID(id) {
		return out, ErrInput
	}
	if e := ValidateCategory(input); e != nil {
		return out, e
	}
	e := s.mutation(ctx, p, "taxonomy.manage", "", key, id, input, func(tx Transaction) (any, error) {
		if e := tx.Lock("category:" + id); e != nil {
			return nil, e
		}
		old, e := tx.Category(id, 0)
		if errors.Is(e, ErrNotFound) {
			if input.Revision != 0 {
				return nil, ErrConflict
			}
			all, e := tx.Categories(100, "", true)
			if e != nil {
				return nil, e
			}
			if len(all) >= 100 {
				return nil, ErrCapacity
			}
		} else if e != nil {
			return nil, e
		} else if old.Revision != input.Revision {
			return nil, ErrConflict
		}
		category := Category{ID: id, Revision: input.Revision + 1, Names: input.Names, Enabled: input.Enabled, Order: input.Order, Fields: input.Fields, GroupBy: input.GroupBy}
		if category.Fields == nil {
			category.Fields = []Field{}
		}
		if e = tx.SaveCategory(category); e != nil {
			return nil, e
		}
		return category, nil
	}, &out)
	if e == nil {
		s.invalidateCategoriesCache()
	}
	return out, e
}
func (s *Service) categoriesCached(ctx context.Context, limit int, after string, includeDisabled bool) (cachedCategoryPage, error) {
	if limit < 1 || limit > 100 || !optionalID(after) {
		return cachedCategoryPage{}, ErrInput
	}
	load := func(loadCtx context.Context) (cachedCategoryPage, error) {
		page := CategoryPage{Items: []Category{}}
		err := s.repo.Transaction(loadCtx, func(tx Transaction) error {
			var txErr error
			page.Items, txErr = tx.Categories(limit, after, includeDisabled)
			return txErr
		})
		if err != nil {
			return cachedCategoryPage{}, err
		}
		if len(page.Items) == limit {
			page.NextCursor = page.Items[len(page.Items)-1].ID
		}
		return encodeCategoryPage(page)
	}
	if s.caches == nil {
		return load(ctx)
	}
	rev := ""
	if rr, ok := s.repo.(metadataRevisionReader); ok {
		r, err := rr.CategoriesRevision(ctx)
		if err != nil {
			return cachedCategoryPage{}, err
		}
		rev = r
	}
	key := categoryCacheKey{limit: limit, after: after, includeDisabled: includeDisabled, rev: rev}
	return s.caches.categories.Get(ctx, key, load)
}

func (s *Service) Categories(ctx context.Context, limit int, after string, includeDisabled bool) (CategoryPage, error) {
	loaded, err := s.categoriesCached(ctx, limit, after, includeDisabled)
	if err != nil {
		return CategoryPage{Items: []Category{}}, err
	}
	return cloneCategoryPage(loaded.page), nil
}

// ReadCategoriesEncoded authorizes the caller live and returns the pre-encoded
// category page payload from the L3 ReadThroughCache so HTTP handlers serve 304/200
// with zero additional JSON marshaling.
func (s *Service) ReadCategoriesEncoded(ctx context.Context, p Principal, limit int, after string, disabled bool) (transport.EncodedPayload, error) {
	if !p.Valid() {
		return transport.EncodedPayload{}, ErrUnauthenticated
	}
	if e := s.auth(ctx, p, "taxonomy.manage", ""); e != nil {
		if !denied(e) {
			return transport.EncodedPayload{}, e
		}
		if disabled {
			return transport.EncodedPayload{}, ErrDenied
		}
		if e = s.auth(ctx, p, "discover", ""); e != nil {
			return transport.EncodedPayload{}, e
		}
	}
	loaded, err := s.categoriesCached(ctx, limit, after, disabled)
	if err != nil {
		return transport.EncodedPayload{}, err
	}
	return loaded.payload, nil
}
func currentCategory(tx Transaction, m Metadata) (Category, error) {
	c, e := tx.Category(m.CategoryID, 0)
	if e != nil {
		return c, e
	}
	if !c.Enabled || c.Revision != m.CategoryRevision {
		return c, ErrConflict
	}
	return c, ValidateAttributes(c, m.Attributes, false)
}

// ReadCategories is the user-facing taxonomy read boundary. Scoped configuration
// access remains independent of campus qualification.
func (s *Service) ReadCategories(ctx context.Context, p Principal, limit int, after string, disabled bool) (CategoryPage, error) {
	if !p.Valid() {
		return CategoryPage{}, ErrUnauthenticated
	}
	if e := s.auth(ctx, p, "taxonomy.manage", ""); e != nil {
		if !denied(e) {
			return CategoryPage{}, e
		}
		if disabled {
			return CategoryPage{}, ErrDenied
		}
		if e = s.auth(ctx, p, "discover", ""); e != nil {
			return CategoryPage{}, e
		}
	}
	return s.Categories(ctx, limit, after, disabled)
}
