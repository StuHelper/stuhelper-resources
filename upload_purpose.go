package resources

import (
	"context"
	"errors"
	"slices"
)

const uploadPurposeAction = "upload-purpose.manage"

type UploadPurposeUpdate struct {
	Purpose  string `json:"purpose"`
	Revision int64  `json:"revision"`
}

type UploadPurposeView struct {
	UploadProfile
	Revision   int64    `json:"revision"`
	Candidates []string `json:"candidates"`
}

type UploadPurposeViewList struct {
	Items []UploadPurposeView `json:"items"`
}

type uploadPurposeKey struct{ school, access string }

func (k uploadPurposeKey) target() string { return k.school + "/" + k.access }

func purposeCandidates(defaults, alternates []UploadProfile) (map[uploadPurposeKey][]string, error) {
	if len(defaults)+len(alternates) > 64 {
		return nil, ErrInput
	}
	results := make(map[uploadPurposeKey][]string, len(defaults))
	seen := make(map[string]bool, len(defaults)+len(alternates))
	for _, p := range defaults {
		k := uploadPurposeKey{p.SchoolID, p.Access}
		if !optionalID(p.SchoolID) || (p.Access != "public" && p.Access != "restricted") ||
			!validID(p.Purpose) || seen[p.Purpose] || len(results[k]) != 0 {
			return nil, ErrInput
		}
		results[k] = []string{p.Purpose}
		seen[p.Purpose] = true
	}
	for _, p := range alternates {
		k := uploadPurposeKey{p.SchoolID, p.Access}
		if p.SchoolID == "" || len(results[k]) == 0 || !validID(p.Purpose) || seen[p.Purpose] {
			return nil, ErrInput
		}
		results[k] = append(results[k], p.Purpose)
		seen[p.Purpose] = true
	}
	return results, nil
}

func (s *Service) readUploadPurpose(tx Transaction, k uploadPurposeKey) (UploadPurposeView, error) {
	candidates := s.uploadPurposes[k]
	if len(candidates) == 0 {
		return UploadPurposeView{}, ErrInput
	}
	policy, err := tx.UploadPurpose(k.school, k.access)
	if errors.Is(err, ErrNotFound) {
		policy = UploadPurposeUpdate{Purpose: candidates[0]}
	} else if err != nil {
		return UploadPurposeView{}, err
	} else if policy.Revision < 1 || !slices.Contains(candidates, policy.Purpose) {
		return UploadPurposeView{}, ErrUnavailable
	}
	return UploadPurposeView{
		UploadProfile: UploadProfile{SchoolID: k.school, Access: k.access, Purpose: policy.Purpose},
		Revision:      policy.Revision, Candidates: slices.Clone(candidates),
	}, nil
}

func (s *Service) currentUploadProfiles(ctx context.Context) ([]UploadProfile, error) {
	out := slices.Clone(s.cfg.UploadProfiles)
	err := s.repo.Transaction(ctx, func(tx Transaction) error {
		for i, p := range out {
			if p.SchoolID == "" {
				continue
			}
			current, err := s.readUploadPurpose(tx, uploadPurposeKey{p.SchoolID, p.Access})
			if err != nil {
				return err
			}
			out[i] = current.UploadProfile
		}
		return nil
	})
	return out, err
}

// CheckUploadPurpose is called only when Media first admits a fresh request.
func (s *Service) CheckUploadPurpose(ctx context.Context, p UploadProfile) error {
	k := uploadPurposeKey{p.SchoolID, p.Access}
	candidates := s.uploadPurposes[k]
	if p.SchoolID == "" && len(candidates) == 1 && candidates[0] == p.Purpose {
		return nil
	}
	return s.repo.Transaction(ctx, func(tx Transaction) error {
		current, err := s.readUploadPurpose(tx, k)
		if err != nil {
			return err
		}
		if p.Purpose != current.Purpose {
			return ErrDenied
		}
		return nil
	})
}

func (s *Service) ListUploadPurposes(ctx context.Context, p Principal) (UploadPurposeViewList, error) {
	out := UploadPurposeViewList{Items: []UploadPurposeView{}}
	if !p.Valid() {
		return out, ErrUnauthenticated
	}
	var scopes []uploadPurposeKey
	schools := make(map[string]bool)
	for _, profile := range s.cfg.UploadProfiles {
		school := profile.SchoolID
		if school == "" {
			continue
		}
		allowed, checked := schools[school]
		if !checked {
			err := s.auth(ctx, p, uploadPurposeAction, school)
			if err != nil && !errors.Is(err, ErrDenied) {
				return UploadPurposeViewList{}, err
			}
			allowed = err == nil
			schools[school] = allowed
		}
		if allowed {
			scopes = append(scopes, uploadPurposeKey{school, profile.Access})
		}
	}
	if len(scopes) == 0 && len(schools) != 0 {
		return out, ErrDenied
	}
	err := s.repo.Transaction(ctx, func(tx Transaction) error {
		for _, k := range scopes {
			setting, err := s.readUploadPurpose(tx, k)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, setting)
		}
		return nil
	})
	return out, err
}

func (s *Service) SetUploadPurpose(ctx context.Context, p Principal, school, access, key string, in UploadPurposeUpdate) (UploadPurposeView, error) {
	var out UploadPurposeView
	if !validID(school) || (access != "public" && access != "restricted") {
		return out, ErrInput
	}
	k := uploadPurposeKey{school, access}
	err := s.mutation(ctx, p, uploadPurposeAction, school, key, k.target(), in, func(tx Transaction) (any, error) {
		if in.Revision < 0 || in.Revision >= maxPolicyRevision || !slices.Contains(s.uploadPurposes[k], in.Purpose) {
			return nil, ErrInput
		}
		if err := tx.Lock("upload-purpose:" + k.target()); err != nil {
			return nil, err
		}
		current, err := s.readUploadPurpose(tx, k)
		if err != nil {
			return nil, err
		}
		if in.Revision != current.Revision {
			return nil, ErrConflict
		}
		in.Revision++
		if err := tx.SaveUploadPurpose(school, access, in); err != nil {
			return nil, err
		}
		current.Purpose, current.Revision = in.Purpose, in.Revision
		return current, nil
	}, &out)
	return out, err
}
