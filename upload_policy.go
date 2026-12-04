package resources

import (
	"context"
	"errors"
	"slices"
	"time"
)

const (
	uploadPolicyAction = "policy.manage"
	uploadPolicyTarget = "upload-policy"
	maxPolicyRevision  = 9007199254740991
)

// UploadPolicyLimits are the host's Media and archive ceilings.
type UploadPolicyLimits struct {
	AllowedTypes    []string `json:"allowed_types"`
	MaxFileSize     int64    `json:"max_file_size"`
	MaxPackageBytes int64    `json:"max_package_bytes"`
	MaxPackageFiles int      `json:"max_package_files"`
	MaxPackageParts int      `json:"max_package_parts"`
}

type UploadPolicy struct {
	Revision int64 `json:"revision"`
	UploadPolicyLimits
	PackageTTLSeconds int `json:"package_ttl_seconds"`
}

type UploadPolicyView struct {
	UploadPolicy
	Limits UploadPolicyLimits `json:"limits"`
}

// initialUploadPolicy imports the existing deployment values once.
func (cfg Config) initialUploadPolicy() UploadPolicy {
	return UploadPolicy{
		UploadPolicyLimits: UploadPolicyLimits{
			AllowedTypes: slices.Clone(cfg.AllowedTypes), MaxFileSize: cfg.MaxFileSize,
			MaxPackageBytes: cfg.MaxPackageBytes, MaxPackageFiles: cfg.MaxPackageFiles, MaxPackageParts: cfg.MaxPackageParts,
		},
		PackageTTLSeconds: int(cfg.PackageTTL / time.Second),
	}
}

func (cfg Config) policyCeilings() UploadPolicyLimits {
	limits := cfg.UploadPolicyLimits
	if limits.AllowedTypes == nil {
		limits.AllowedTypes = cfg.AllowedTypes
	}
	if limits.MaxFileSize == 0 {
		limits.MaxFileSize = 1 << 30
	}
	if limits.MaxPackageBytes == 0 {
		limits.MaxPackageBytes = 4 << 30
	}
	if limits.MaxPackageFiles == 0 {
		limits.MaxPackageFiles = 100
	}
	if limits.MaxPackageParts == 0 {
		limits.MaxPackageParts = 100
	}
	limits.AllowedTypes = slices.Clone(limits.AllowedTypes)
	return limits
}

func (limits UploadPolicyLimits) valid() bool {
	if len(limits.AllowedTypes) == 0 || len(limits.AllowedTypes) > 100 ||
		limits.MaxFileSize < 1 || limits.MaxFileSize > 1<<30 ||
		limits.MaxPackageBytes < limits.MaxFileSize || limits.MaxPackageBytes > 4<<30 ||
		limits.MaxPackageFiles < 1 || limits.MaxPackageFiles > 100 ||
		limits.MaxPackageParts < 1 || limits.MaxPackageParts > 100 {
		return false
	}
	seen := make(map[string]bool, len(limits.AllowedTypes))
	for _, mimeType := range limits.AllowedTypes {
		if mimeType == "" || !text(mimeType, 200) || seen[mimeType] {
			return false
		}
		seen[mimeType] = true
	}
	return true
}

func (p UploadPolicy) valid(limits UploadPolicyLimits) bool {
	if !p.UploadPolicyLimits.valid() || p.Revision < 0 || p.Revision > maxPolicyRevision ||
		p.PackageTTLSeconds < 60 || p.PackageTTLSeconds > 3600 ||
		p.MaxFileSize > limits.MaxFileSize || p.MaxPackageBytes > limits.MaxPackageBytes ||
		p.MaxPackageFiles > limits.MaxPackageFiles || p.MaxPackageParts > limits.MaxPackageParts {
		return false
	}
	for _, mimeType := range p.AllowedTypes {
		if !slices.Contains(limits.AllowedTypes, mimeType) {
			return false
		}
	}
	return true
}

// BootstrapUploadPolicy imports the existing settings once, before the host
// serves its first request. An existing revision must fit its Media ceilings.
func (s *Service) BootstrapUploadPolicy(ctx context.Context) error {
	return s.repo.Transaction(ctx, func(tx Transaction) error {
		if err := tx.Lock(uploadPolicyTarget); err != nil {
			return err
		}
		current, err := s.readUploadPolicy(tx)
		if err != nil || current.Revision > 0 {
			return err
		}
		current.Revision = 1
		return tx.SaveUploadPolicy(current)
	})
}

func (s *Service) readUploadPolicy(tx Transaction) (UploadPolicy, error) {
	policy, err := tx.UploadPolicy()
	if errors.Is(err, ErrNotFound) {
		return s.cfg.initialUploadPolicy(), nil
	}
	if err != nil {
		return UploadPolicy{}, err
	}
	if policy.Revision < 1 || !policy.valid(s.cfg.UploadPolicyLimits) {
		return UploadPolicy{}, ErrUnavailable
	}
	return policy, nil
}

func (s *Service) currentUploadPolicy(ctx context.Context) (UploadPolicy, error) {
	var policy UploadPolicy
	work, cancel := context.WithTimeout(ctx, s.cfg.OperationTimeout)
	defer cancel()
	err := s.repo.Transaction(work, func(tx Transaction) error {
		var err error
		policy, err = s.readUploadPolicy(tx)
		return err
	})
	return policy, normalizeDepError(ctx, err)
}

func (s *Service) CurrentUploadLimits(ctx context.Context) (UploadPolicyLimits, error) {
	policy, err := s.currentUploadPolicy(ctx)
	return policy.UploadPolicyLimits, err
}

func (s *Service) GetUploadPolicy(ctx context.Context, p Principal) (UploadPolicyView, error) {
	if err := s.auth(ctx, p, uploadPolicyAction, ""); err != nil {
		return UploadPolicyView{}, err
	}
	policy, err := s.currentUploadPolicy(ctx)
	if err != nil {
		return UploadPolicyView{}, err
	}
	limits := s.cfg.UploadPolicyLimits
	limits.AllowedTypes = slices.Clone(limits.AllowedTypes)
	return UploadPolicyView{UploadPolicy: policy, Limits: limits}, nil
}

func (s *Service) SetUploadPolicy(ctx context.Context, p Principal, key string, in UploadPolicy) (UploadPolicy, error) {
	var out UploadPolicy
	err := s.mutation(ctx, p, uploadPolicyAction, "", key, uploadPolicyTarget, in, func(tx Transaction) (any, error) {
		if !in.valid(s.cfg.UploadPolicyLimits) {
			return nil, ErrInput
		}
		if err := tx.Lock(uploadPolicyTarget); err != nil {
			return nil, err
		}
		current, err := s.readUploadPolicy(tx)
		if err != nil {
			return nil, err
		}
		if current.Revision != in.Revision || current.Revision == maxPolicyRevision {
			return nil, ErrConflict
		}
		in.Revision++
		if err := tx.SaveUploadPolicy(in); err != nil {
			return nil, err
		}
		return in, nil
	}, &out)
	return out, err
}

// Retained attachments already passed intake under their original policy.
func (s *Service) checkAttachmentsPolicy(tx Transaction, current Version, files ...FileEvidence) error {
	var fresh []File
	for _, f := range files {
		if _, retained := current.Attachment(f.File.VersionID); !retained {
			fresh = append(fresh, f.File)
		}
	}
	if len(fresh) == 0 {
		return nil
	}
	policy, err := s.readUploadPolicy(tx)
	if err != nil {
		return err
	}
	for _, f := range fresh {
		if f.Size > policy.MaxFileSize || !slices.Contains(policy.AllowedTypes, f.ContentType) {
			return ErrDenied
		}
	}
	return nil
}
