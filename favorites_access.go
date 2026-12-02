package resources

import "context"

// VisibleResourceIDs returns the currently published IDs in the caller's school
// that the principal can discover. Favorites uses these IDs to generate links.
func (s *Service) VisibleResourceIDs(ctx context.Context, p Principal, school string, ids []string) ([]string, error) {
	if !validID(school) {
		return nil, ErrInput
	}
	documents, err := s.DiscoveryCurrent(ctx, p, ids)
	if err != nil {
		return nil, err
	}
	visible := make([]string, 0, len(documents))
	for _, document := range documents {
		if document.SchoolID == school {
			visible = append(visible, document.Target.ID)
		}
	}
	return visible, nil
}
