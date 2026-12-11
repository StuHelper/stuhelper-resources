package resources

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/StuHelper/stuhelper-platform/transport"
)

func (s *Service) PutDirectory(ctx context.Context, p Principal, id, key string, in DirectoryWrite) (Directory, error) {
	var out Directory
	if !p.Valid() {
		return out, ErrUnauthenticated
	}
	if !validID(id) || !validID(key) || !validID(in.SchoolID) || !optionalID(in.CourseID) || !optionalID(in.ParentID) || in.ParentID == id || in.Revision < 0 || !names(in.Names) {
		return out, ErrInput
	}
	if e := s.auth(ctx, p, "directories.manage", in.SchoolID); e != nil {
		return out, e
	}
	if hit, e := s.precheckReplay(ctx, p, "directories.manage", id, key, in, &out); e != nil || hit {
		return out, e
	}
	work, cancel := context.WithTimeout(ctx, s.cfg.OperationTimeout)
	defer cancel()
	if e := s.deps.Catalog.Validate(work, Associations{SchoolID: in.SchoolID, CourseID: in.CourseID}); e != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if errors.Is(e, ErrInput) || errors.Is(e, ErrNotFound) {
			return out, ErrInput
		}
		return out, ErrUnavailable
	}
	e := s.mutation(ctx, p, "directories.manage", in.SchoolID, key, id, in, func(tx Transaction) (any, error) {
		if e := tx.Lock("directories:" + in.SchoolID); e != nil {
			return nil, e
		}
		old, e := tx.Directory(id)
		if errors.Is(e, ErrNotFound) {
			if in.Revision != 0 {
				return nil, ErrConflict
			}
		} else if e != nil {
			return nil, e
		} else if old.Revision != in.Revision || old.SchoolID != in.SchoolID || old.CourseID != in.CourseID {
			return nil, ErrConflict
		}
		depth := 1
		seen := map[string]bool{id: true}
		parent := in.ParentID
		for parent != "" {
			if seen[parent] {
				return nil, ErrInput
			}
			seen[parent] = true
			depth++
			if depth > s.cfg.MaxDirectoryDepth {
				return nil, ErrInput
			}
			d, e := tx.Directory(parent)
			if e != nil {
				return nil, e
			}
			if !d.Enabled || d.SchoolID != in.SchoolID || d.CourseID != "" && d.CourseID != in.CourseID {
				return nil, ErrInput
			}
			parent = d.ParentID
		}
		// A moved subtree must fit too, so moving a parent cannot bypass depth limits.
		budget := 1000
		subDepth, e := directoryDepth(tx, in.SchoolID, id, map[string]bool{}, &budget)
		if e != nil {
			return nil, e
		}
		if depth+subDepth-1 > s.cfg.MaxDirectoryDepth {
			return nil, ErrInput
		}
		out = Directory{ID: id, Revision: in.Revision + 1, SchoolID: in.SchoolID, CourseID: in.CourseID, ParentID: in.ParentID, Names: in.Names, Enabled: in.Enabled}
		if e = tx.SaveDirectory(out); e != nil {
			return nil, e
		}
		return out, nil
	}, &out)
	if e == nil {
		s.invalidateDirectoryCache(in.SchoolID)
	}
	return out, e
}
func directoryDepth(tx Transaction, school, id string, seen map[string]bool, budget *int) (int, error) {
	if seen[id] {
		return 0, ErrConflict
	}
	seen[id] = true
	*budget--
	if *budget < 0 {
		return 0, ErrCapacity
	}
	children, e := tx.Directories(school, "", id, 101, "")
	if e != nil {
		return 0, e
	}
	if len(children) > 100 {
		return 0, ErrCapacity
	}
	deepest := 1
	for _, child := range children {
		depth, e := directoryDepth(tx, school, child.ID, seen, budget)
		if e != nil {
			return 0, e
		}
		if depth+1 > deepest {
			deepest = depth + 1
		}
	}
	return deepest, nil
}

type CourseTreeTransaction interface {
	CourseDirectories(school, course string, limit int) ([]Directory, error)
}

// School-wide ancestors can be outside the course result. Resolve each at
// most once, and only expose course children connected to an enabled root.
func visibleSchoolParent(tx Transaction, school, id string, depth int, cache map[string]bool) (bool, error) {
	if id == "" {
		return true, nil
	}
	if v, ok := cache[id]; ok {
		return v, nil
	}
	if depth == 0 {
		return false, nil
	}
	parent, err := tx.Directory(id)
	if errors.Is(err, ErrNotFound) {
		cache[id] = false
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !parent.Enabled || parent.SchoolID != school || parent.CourseID != "" {
		cache[id] = false
		return false, nil
	}
	visible, err := visibleSchoolParent(tx, school, parent.ParentID, depth-1, cache)
	if err == nil {
		cache[id] = visible
	}
	return visible, err
}

func (s *Service) courseDirectoryTreeCached(ctx context.Context, p Principal, school, course string) (cachedDirTreePage, error) {
	if !validID(school) || !validID(course) {
		return cachedDirTreePage{}, ErrInput
	}
	isManager := false
	if e := s.auth(ctx, p, "directories.manage", school); e == nil {
		isManager = true
	} else if !denied(e) {
		return cachedDirTreePage{}, e
	} else if e = s.auth(ctx, p, "discover", school); e != nil {
		return cachedDirTreePage{}, e
	}
	load := func(loadCtx context.Context) (cachedDirTreePage, error) {
		page := DirectoryPage{Items: []Directory{}}
		var all []Directory
		byID := map[string]Directory{}
		visibleParents := map[string]bool{}
		work, cancel := context.WithTimeout(loadCtx, s.cfg.OperationTimeout)
		defer cancel()
		err := s.repo.Transaction(work, func(tx Transaction) error {
			port, ok := tx.(CourseTreeTransaction)
			if !ok {
				return ErrUnavailable
			}
			var txErr error
			all, txErr = port.CourseDirectories(school, course, 501)
			if txErr != nil {
				return txErr
			}
			if len(all) > 500 {
				return ErrCapacity
			}
			for _, d := range all {
				byID[d.ID] = d
			}
			if !isManager {
				for _, d := range all {
					if _, local := byID[d.ParentID]; d.Enabled && d.ParentID != "" && !local {
						if _, txErr := visibleSchoolParent(tx, school, d.ParentID, s.cfg.MaxDirectoryDepth, visibleParents); txErr != nil {
							return txErr
						}
					}
				}
			}
			return nil
		})
		if err != nil {
			return cachedDirTreePage{}, err
		}
		children := make(map[string][]Directory, len(all))
		var roots []Directory
		for _, d := range all {
			if !isManager && !d.Enabled {
				continue
			}
			if d.ParentID == "" {
				roots = append(roots, d)
				continue
			}
			parent, inCourse := byID[d.ParentID]
			if !inCourse {
				if isManager || visibleParents[d.ParentID] {
					roots = append(roots, d)
				}
				continue
			}
			if !isManager && !parent.Enabled {
				continue
			}
			children[d.ParentID] = append(children[d.ParentID], d)
		}
		queue := roots
		seen := make(map[string]bool, len(all))
		for len(queue) > 0 {
			curr := queue[0]
			queue = queue[1:]
			if seen[curr.ID] {
				continue
			}
			seen[curr.ID] = true
			page.Items = append(page.Items, curr)
			queue = append(queue, children[curr.ID]...)
		}
		return encodeDirectoryPage(page)
	}
	if s.caches == nil {
		return load(ctx)
	}
	rev := ""
	if rr, ok := s.repo.(metadataRevisionReader); ok {
		r, err := rr.DirectoriesRevision(ctx, school, course)
		if err != nil {
			return cachedDirTreePage{}, err
		}
		rev = r
	}
	cacheKey := dirTreeCacheKey{school: school, course: course, isManager: isManager, rev: rev}
	return s.caches.dirTrees.Get(ctx, cacheKey, load)
}

func (s *Service) CourseDirectoryTree(ctx context.Context, p Principal, school, course string) (DirectoryPage, error) {
	loaded, err := s.courseDirectoryTreeCached(ctx, p, school, course)
	if err != nil {
		return DirectoryPage{Items: []Directory{}}, err
	}
	return cloneDirectoryPage(loaded.page), nil
}

// CourseDirectoryTreeEncoded authorizes live and returns the pre-encoded directory
// tree payload from L3 ReadThroughCache so HTTP 304/200 skips json.Marshal.
func (s *Service) CourseDirectoryTreeEncoded(ctx context.Context, p Principal, school, course string) (transport.EncodedPayload, error) {
	loaded, err := s.courseDirectoryTreeCached(ctx, p, school, course)
	if err != nil {
		return transport.EncodedPayload{}, err
	}
	return loaded.payload, nil
}

func (s *Service) Directories(ctx context.Context, p Principal, school, course, parent string, n int, after string) (DirectoryPage, error) {
	out := DirectoryPage{Items: []Directory{}}
	if !p.Valid() {
		return out, ErrUnauthenticated
	}
	if !validID(school) || !optionalID(course) || !optionalID(parent) || n < 1 || n > 100 {
		return out, ErrInput
	}
	includeDisabled := true
	if e := s.auth(ctx, p, "directories.manage", school); e != nil {
		if !denied(e) {
			return out, e
		}
		includeDisabled = false
		if e = s.auth(ctx, p, "discover", school); e != nil {
			return out, e
		}
	}
	work, cancel := context.WithTimeout(ctx, s.cfg.OperationTimeout)
	defer cancel()
	scopeParts, _ := json.Marshal([]any{p.Key(), school, course, parent, includeDisabled})
	scope := "resources.directories.v1:" + string(scopeParts)
	cursor, e := openListCursor[string](work, s.repo, scope, after)
	if e != nil {
		return out, e
	}
	if cursor.Page > 0 && !validID(cursor.Position) {
		return out, ErrInput
	}
	after = cursor.Position
	pageSize := n + 1
	e = s.repo.Transaction(work, func(tx Transaction) error {
		if !includeDisabled && parent != "" {
			enabled, err := directoryChainEnabled(tx, parent)
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					return nil
				}
				return err
			}
			if !enabled {
				return nil
			}
		}
		if port, ok := tx.(interface {
			DirectoriesFiltered(string, string, string, int, string, bool) ([]Directory, error)
		}); ok {
			var err error
			out.Items, err = port.DirectoriesFiltered(school, course, parent, pageSize, after, includeDisabled)
			return err
		}
		if includeDisabled {
			var err error
			out.Items, err = tx.Directories(school, course, parent, pageSize, after)
			return err
		}
		// Legacy repositories return disabled entries too. Advance by the last
		// scanned ID while collecting the requested number of visible entries.
		const batchSize = 100
		cursor := after
		for len(out.Items) < pageSize {
			if err := work.Err(); err != nil {
				return err
			}
			items, err := tx.Directories(school, course, parent, batchSize, cursor)
			if err != nil {
				return err
			}
			for _, item := range items {
				if item.Enabled {
					out.Items = append(out.Items, item)
					if len(out.Items) == pageSize {
						return nil
					}
				}
			}
			if len(items) < batchSize {
				break
			}
			next := items[len(items)-1].ID
			if next <= cursor {
				return ErrUnavailable
			}
			cursor = next
		}
		return nil
	})
	if e != nil {
		return DirectoryPage{}, e
	}
	if len(out.Items) > n {
		out.Items = out.Items[:n]
		if cursor.Page+1 < maxListPages {
			out.NextCursor, e = sealListCursor(work, s.repo, scope, listCursor[string]{Position: out.Items[n-1].ID, Page: cursor.Page + 1})
			if e != nil {
				return DirectoryPage{}, e
			}
		}
	}
	return out, nil
}

const maxDirectoryPackageCandidates = 10_000

func directoryChainEnabled(tx Transaction, id string) (bool, error) {
	curID := id
	for depth := 0; depth < 32 && curID != ""; depth++ {
		dir, err := tx.Directory(curID)
		if err != nil {
			return false, err
		}
		if !dir.Enabled {
			return false, nil
		}
		curID = dir.ParentID
	}
	return curID == "", nil
}

func (s *Service) directoryResources(ctx context.Context, p Principal, id string) ([]string, string, error) {
	var root Directory
	var chainEnabled bool
	if err := s.repo.Transaction(ctx, func(tx Transaction) error {
		var err error
		root, err = tx.Directory(id)
		if err != nil {
			return err
		}
		chainEnabled, err = directoryChainEnabled(tx, id)
		return err
	}); err != nil {
		return nil, "", err
	}
	// Authorize school scope BEFORE checking enabled state so callers cannot
	// distinguish disabled vs enabled directories in another school (403/404 oracle).
	if err := s.auth(ctx, p, "package", root.SchoolID); err != nil {
		return nil, "", err
	}
	if !chainEnabled {
		return nil, "", ErrNotFound
	}
	ids := []string{}
	err := s.repo.Transaction(ctx, func(tx Transaction) error {
		queue := []string{id}
		seen := map[string]bool{}
		for len(queue) > 0 {
			dir := queue[0]
			queue = queue[1:]
			if seen[dir] {
				return ErrConflict
			}
			seen[dir] = true
			if len(seen) > 1000 {
				return ErrCapacity
			}
			children, e := tx.Directories(root.SchoolID, "", dir, 101, "")
			if e != nil {
				return e
			}
			if len(children) > 100 {
				return ErrCapacity
			}
			for _, child := range children {
				if child.Enabled {
					queue = append(queue, child.ID)
				}
			}
			after := ""
			for {
				records, e := tx.List(Filter{SchoolID: root.SchoolID, DirectoryID: dir, After: after, Limit: 100})
				if e != nil {
					return e
				}
				for _, r := range records {
					ids = append(ids, r.ID)
					if len(ids) > maxDirectoryPackageCandidates {
						return ErrCapacity
					}
				}
				if len(records) < 100 {
					break
				}
				after = records[len(records)-1].ID
			}
		}
		return nil
	})
	return ids, root.SchoolID, err
}
func (s *Service) packageAdmissionLimits(ctx context.Context, policy UploadPolicy) (int, int64, error) {
	maxFiles, maxBytes := policy.MaxPackageFiles, policy.MaxPackageBytes
	if s.policies != nil {
		pFiles, pBytes, err := s.bundlePolicyLimits(ctx)
		if err != nil {
			return 0, 0, err
		}
		// Unified dynamic policy is authoritative for business bundle quotas,
		// clamped only by deployment hard ceilings and live Media hard ceilings.
		ceilings := s.cfg.policyCeilings()
		maxFiles = min(pFiles, ceilings.MaxPackageFiles)
		maxBytes = min(pBytes, ceilings.MaxPackageBytes)
	}
	source, ok := s.deps.Files.(ArchiveAdmissionPolicy)
	if !ok {
		return maxFiles, maxBytes, nil
	}
	work, cancel := context.WithTimeout(ctx, s.cfg.OperationTimeout)
	defer cancel()
	files, bytes, err := source.ArchiveAdmissionLimits(work)
	if ctx.Err() != nil {
		return 0, 0, ctx.Err()
	}
	if err != nil || work.Err() != nil || files < 1 || bytes < 1 {
		return 0, 0, ErrUnavailable
	}
	return min(files, maxFiles), min(bytes, maxBytes), nil
}

func (s *Service) CreatePackage(ctx context.Context, p Principal, key string, in PackageRequest) (Package, error) {
	var out Package
	if !p.Valid() {
		return out, ErrUnauthenticated
	}
	if !validID(key) || in.DirectoryID == "" && len(in.ResourceIDs) == 0 || in.DirectoryID != "" && len(in.ResourceIDs) > 0 || !optionalID(in.DirectoryID) {
		return out, ErrInput
	}
	s = s.withRequestAuthority()
	if e := s.auth(ctx, p, "package", ""); e != nil {
		return out, e
	}
	if hit, e := s.precheckReplay(ctx, p, "package", "", key, in, &out); e != nil {
		return Package{}, e
	} else if hit {
		checked, e := s.GetPackage(ctx, p, out.ID)
		if e != nil {
			return Package{}, e
		}
		return checked.Package, nil
	}
	policy, err := s.currentUploadPolicy(ctx)
	if err != nil {
		return out, err
	}
	maxFiles, maxBytes, err := s.packageAdmissionLimits(ctx, policy)
	if err != nil {
		return out, err
	}
	if len(in.ResourceIDs) > maxFiles*policy.MaxPackageParts {
		return out, ErrInput
	}
	ids := in.ResourceIDs
	schools := map[string]bool{}
	if in.DirectoryID != "" {
		var e error
		var dirSchool string
		ids, dirSchool, e = s.directoryResources(ctx, p, in.DirectoryID)
		if e != nil {
			return out, e
		}
		schools[dirSchool] = true
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if !validID(id) || seen[id] {
			return out, ErrInput
		}
		seen[id] = true
	}
	selections, itemErrs, e := s.selectBatch(ctx, p, ids)
	if e != nil {
		return out, e
	}
	selected := [][]Selection{}
	parts := []PackagePart{}
	for _, id := range ids {
		if e := itemErrs[id]; e != nil {
			if denied(e) || errors.Is(e, ErrNotFound) {
				continue
			}
			return out, e
		}
		selection := selections[id]
		if schoolID := selection.schoolID; schoolID != "" {
			schools[schoolID] = true
		}
		for _, file := range selection.files {
			if file.File.Size > maxBytes {
				return out, ErrCapacity
			}
			if len(parts) == 0 || len(parts[len(parts)-1].Files) >= maxFiles || parts[len(parts)-1].Bytes+file.File.Size > maxBytes {
				if len(parts) >= policy.MaxPackageParts {
					return out, ErrCapacity
				}
				parts = append(parts, PackagePart{Number: len(parts) + 1, Files: []File{}})
				selected = append(selected, []Selection{})
			}
			n := len(parts) - 1
			parts[n].Files = append(parts[n].Files, file.File)
			parts[n].Bytes += file.File.Size
			selected[n] = append(selected[n], file)
		}
	}
	if len(parts) == 0 {
		return out, ErrNotFound
	}
	auditSchool := ""
	if len(schools) == 1 {
		for sc := range schools {
			auditSchool = sc
		}
	}
	replayed, e := s.mutationWithReplay(ctx, p, "package", "", auditSchool, key, "", in, &mutationBudget{}, func(tx Transaction) (any, error) {
		out = Package{ID: newID(), Parts: parts, ExpiresAt: s.now().Add(time.Duration(policy.PackageTTLSeconds) * time.Second)}
		if e := tx.SavePackage(PackageRecord{Package: out, Owner: p, Selections: selected}); e != nil {
			return nil, e
		}
		return out, nil
	}, &out)
	if e != nil {
		return Package{}, e
	}
	if replayed {
		checked, e := s.GetPackage(ctx, p, out.ID)
		if e != nil {
			return Package{}, e
		}
		return checked.Package, nil
	}
	return out, nil
}
func (s *Service) verifyPackageSelections(ctx context.Context, p Principal, groups [][]Selection) error {
	ids := []string{}
	seen := map[string]bool{}
	for _, part := range groups {
		for _, old := range part {
			if !seen[old.ResourceID] {
				seen[old.ResourceID] = true
				ids = append(ids, old.ResourceID)
			}
		}
	}
	selections, itemErrs, err := s.selectBatch(ctx, p, ids)
	if err != nil {
		return err
	}
	for _, part := range groups {
		for _, old := range part {
			if e := itemErrs[old.ResourceID]; e != nil {
				return e
			}
			if !slices.Contains(selections[old.ResourceID].files, old) {
				return ErrConflict
			}
		}
	}
	return nil
}
func (s *Service) GetPackage(ctx context.Context, p Principal, id string) (PackageRecord, error) {
	var out PackageRecord
	if !p.Valid() {
		return out, ErrUnauthenticated
	}
	if !validID(id) {
		return out, ErrInput
	}
	s = s.withRequestAuthority()
	e := s.repo.Transaction(ctx, func(tx Transaction) error { var e error; out, e = tx.Package(id); return e })
	if e != nil {
		return PackageRecord{}, e
	}
	if out.Owner != p {
		return PackageRecord{}, ErrNotFound
	}
	if !s.now().Before(out.Package.ExpiresAt) {
		return PackageRecord{}, ErrConflict
	}
	// Recheck before exposing the manifest as well as before delivering bytes.
	if e = s.verifyPackageSelections(ctx, p, out.Selections); e != nil {
		return PackageRecord{}, e
	}
	return out, nil
}
func (s *Service) DownloadPackage(ctx context.Context, p Principal, id string, part int, w io.Writer) error {
	if !p.Valid() {
		return ErrUnauthenticated
	}
	if !validID(id) {
		return ErrInput
	}
	s = s.withRequestAuthority()
	var bundle PackageRecord
	e := s.repo.Transaction(ctx, func(tx Transaction) error { var e error; bundle, e = tx.Package(id); return e })
	if e != nil {
		return e
	}
	if bundle.Owner != p {
		return ErrNotFound
	}
	if !s.now().Before(bundle.Package.ExpiresAt) {
		return ErrConflict
	}
	if part < 1 || part > len(bundle.Selections) {
		return ErrInput
	}
	if e = s.verifyPackageSelections(ctx, p, [][]Selection{bundle.Selections[part-1]}); e != nil {
		return e
	}
	return s.withStreamIdleTimeout(ctx, w, func(streamCtx context.Context, out io.Writer) error {
		return s.deps.Files.Archive(streamCtx, p, bundle.Selections[part-1], out)
	})
}
