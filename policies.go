package resources

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/StuHelper/stuhelper-platform/policy"
)

const (
	PolicyMaxTagsPerItem = "resources.max_tags_per_item"
	PolicyBundleMaxFiles = "resources.bundle_max_files"
	PolicyBundleMaxBytes = "resources.bundle_max_bytes"

	defaultMaxTagsPerItem = 20
	defaultBundleMaxFiles = 100
	defaultBundleMaxBytes = 1 << 30 // 1 GiB
)

// PolicyDescriptors returns all dynamic configuration descriptors owned by resources.
func PolicyDescriptors() []policy.Descriptor {
	tagsMin, tagsMax := int64(1), int64(50)
	filesMin, filesMax := int64(1), int64(100)
	bytesMin, bytesMax := int64(1<<20), int64(4<<30)
	return []policy.Descriptor{
		{
			Key: PolicyMaxTagsPerItem, Module: "resources", Scope: policy.Global,
			ValueType: policy.Int, Unit: "items",
			Default: json.RawMessage(strconv.Itoa(defaultMaxTagsPerItem)),
			Min:     &tagsMin, Max: &tagsMax,
			TitleKey: "policy.resources.max_tags_per_item.title", DescriptionKey: "policy.resources.max_tags_per_item.description",
		},
		{
			Key: PolicyBundleMaxFiles, Module: "resources", Scope: policy.Global,
			ValueType: policy.Int, Unit: "files",
			Default: json.RawMessage(strconv.Itoa(defaultBundleMaxFiles)),
			Min:     &filesMin, Max: &filesMax,
			TitleKey: "policy.resources.bundle_max_files.title", DescriptionKey: "policy.resources.bundle_max_files.description",
		},
		{
			Key: PolicyBundleMaxBytes, Module: "resources", Scope: policy.Global,
			ValueType: policy.Bytes, Unit: "bytes",
			Default: json.RawMessage(strconv.FormatInt(defaultBundleMaxBytes, 10)),
			Min:     &bytesMin, Max: &bytesMax,
			TitleKey: "policy.resources.bundle_max_bytes.title", DescriptionKey: "policy.resources.bundle_max_bytes.description",
		},
	}
}

func (s *Service) maxTagsPerItem(ctx context.Context) (int, error) {
	if s.policies == nil {
		return defaultMaxTagsPerItem, nil
	}
	v, err := (policy.Getter[int]{Store: s.policies, Key: PolicyMaxTagsPerItem}).Get(ctx, "")
	if err != nil {
		return 0, ErrUnavailable
	}
	return v, nil
}

func (s *Service) bundlePolicyLimits(ctx context.Context) (int, int64, error) {
	if s.policies == nil {
		return defaultBundleMaxFiles, defaultBundleMaxBytes, nil
	}
	files, err := (policy.Getter[int]{Store: s.policies, Key: PolicyBundleMaxFiles}).Get(ctx, "")
	if err != nil {
		return 0, 0, ErrUnavailable
	}
	bytes, err := (policy.Getter[int64]{Store: s.policies, Key: PolicyBundleMaxBytes}).Get(ctx, "")
	if err != nil {
		return 0, 0, ErrUnavailable
	}
	return files, bytes, nil
}
