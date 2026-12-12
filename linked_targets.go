package resources

import "context"

// VisibleLinkedTargets exposes only current, published, same-school links.
// Public items require discovery. Restricted items also require delivery rights.
func (s *Service) VisibleLinkedTargets(ctx context.Context, p Principal, school string, ids []string) (map[string]bool, error) {
	if !p.Valid() {
		return nil, ErrUnauthenticated
	}
	if !validID(school) {
		return nil, ErrInput
	}
	s = s.withRequestAuthority()
	var records map[string]Record
	var versions map[string]VersionRecord
	var facts map[string]AccessFacts
	err := s.repo.Transaction(ctx, func(tx Transaction) error {
		reader, ok := tx.(BatchReadTransaction)
		if !ok {
			return ErrUnavailable
		}
		var err error
		records, err = reader.RecordsByIDs(ids)
		if err != nil {
			return err
		}
		active := make([]string, 0, len(records))
		for id, r := range records {
			if !validID(id) || r.SchoolID != school || r.State != "published" || r.ActiveID == "" {
				delete(records, id)
				continue
			}
			active = append(active, r.ActiveID)
		}
		versions, err = reader.VersionsByIDs(active)
		if err != nil {
			return err
		}
		targets := make([]AccessFactTarget, 0, len(records))
		for id, r := range records {
			v := versions[r.ActiveID].Version
			if v.Metadata.Associations.SchoolID != school || v.State != "published" {
				delete(records, id)
				continue
			}
			if v.Metadata.Access != "public" {
				targets = append(targets, AccessFactTarget{ResourceID: id, SchoolID: school, DirectoryID: v.Metadata.DirectoryID, CategoryID: v.Metadata.CategoryID})
			}
		}
		facts, err = reader.AccessFactsBatch(p.Key(), s.now(), targets)
		return err
	})
	if err != nil {
		return nil, err
	}
	visible := make(map[string]bool, len(records))
	for id, r := range records {
		v := versions[r.ActiveID]
		if v.Version.Metadata.Access == "public" {
			if r.Owner != p {
				err = s.auth(ctx, p, "manage", school)
				if denied(err) {
					err = s.auth(ctx, p, "discover", school)
				}
			} else {
				err = nil
			}
		} else {
			f := facts[id]
			_, err = s.access(ctx, p, r, v, &f)
		}
		if err == nil {
			visible[id] = true
		} else if !denied(err) {
			return nil, err
		}
	}
	return visible, nil
}
