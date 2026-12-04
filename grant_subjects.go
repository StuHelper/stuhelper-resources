package resources

import "context"

func (s *Service) addGrantSubjects(ctx context.Context, actor Principal, school string, grants []Grant) error {
	if s.deps.GrantSubjects == nil || len(grants) == 0 {
		return nil
	}
	subjects := make([]Principal, len(grants))
	validSubjects := make([]Principal, 0, len(grants))
	for i, grant := range grants {
		p, err := ParsePrincipalKey(grant.SubjectKey)
		if err != nil {
			continue
		}
		subjects[i] = p
		validSubjects = append(validSubjects, p)
	}
	if len(validSubjects) == 0 {
		return nil
	}
	work, cancel := context.WithTimeout(ctx, s.cfg.OperationTimeout)
	defer cancel()
	labels, err := s.deps.GrantSubjects.GrantSubjects(work, actor, school, validSubjects)
	if err != nil {
		return ErrUnavailable
	}
	for i, p := range subjects {
		label := labels[p]
		if text(label.Label, 256) {
			grants[i].SubjectLabel = label.Label
		}
		if text(label.ShortID, 128) {
			grants[i].SubjectShortID = label.ShortID
		}
	}
	return nil
}
