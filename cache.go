package resources

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/StuHelper/stuhelper-platform/cache"
	"github.com/StuHelper/stuhelper-platform/transport"
)

const (
	defaultCategoriesCacheSize = 256
	defaultDirTreeCacheSize    = 2048
	defaultVersionCacheSize    = 4096
	defaultMetadataCacheTTL    = 15 * time.Second
	defaultVersionCacheTTL     = 60 * time.Second
)

type categoryCacheKey struct {
	limit           int
	after           string
	includeDisabled bool
	rev             string
}

type dirTreeCacheKey struct {
	school    string
	course    string
	isManager bool
	rev       string
}

type metadataRevisionReader interface {
	CategoriesRevision(ctx context.Context) (string, error)
	DirectoriesRevision(ctx context.Context, school, course string) (string, error)
}

type cachedCategoryPage struct {
	page    CategoryPage
	payload transport.EncodedPayload
}

type cachedDirTreePage struct {
	page    DirectoryPage
	payload transport.EncodedPayload
}

type serviceCaches struct {
	categories        *cache.ReadThroughCache[categoryCacheKey, cachedCategoryPage]
	dirTrees          *cache.ReadThroughCache[dirTreeCacheKey, cachedDirTreePage]
	publishedVersions *cache.ReadThroughCache[string, VersionRecord]
}

func newServiceCaches() *serviceCaches {
	return &serviceCaches{
		categories:        cache.New[categoryCacheKey, cachedCategoryPage](defaultCategoriesCacheSize, defaultMetadataCacheTTL),
		dirTrees:          cache.New[dirTreeCacheKey, cachedDirTreePage](defaultDirTreeCacheSize, defaultMetadataCacheTTL),
		publishedVersions: cache.New[string, VersionRecord](defaultVersionCacheSize, defaultVersionCacheTTL),
	}
}

func encodeCategoryPage(page CategoryPage) (cachedCategoryPage, error) {
	var b strings.Builder
	for _, c := range page.Items {
		b.WriteString(c.ID)
		b.WriteByte(':')
		b.WriteString(strconv.FormatInt(c.Revision, 10))
		b.WriteByte(';')
	}
	b.WriteString(page.NextCursor)
	sum := sha256.Sum256([]byte(b.String()))
	payload, err := transport.EncodeJSONPayload("cat:"+hex.EncodeToString(sum[:16]), page)
	if err != nil {
		return cachedCategoryPage{}, ErrUnavailable
	}
	return cachedCategoryPage{page: page, payload: payload}, nil
}

func encodeDirectoryPage(page DirectoryPage) (cachedDirTreePage, error) {
	var b strings.Builder
	for _, d := range page.Items {
		b.WriteString(d.ID)
		b.WriteByte(':')
		b.WriteString(strconv.FormatInt(d.Revision, 10))
		b.WriteByte(';')
	}
	b.WriteString(page.NextCursor)
	sum := sha256.Sum256([]byte(b.String()))
	payload, err := transport.EncodeJSONPayload("dir:"+hex.EncodeToString(sum[:16]), page)
	if err != nil {
		return cachedDirTreePage{}, ErrUnavailable
	}
	return cachedDirTreePage{page: page, payload: payload}, nil
}

func (s *Service) invalidateCategoriesCache() {
	if s == nil || s.caches == nil {
		return
	}
	s.caches.categories.InvalidateAll()
}

func (s *Service) invalidateDirectoryCache(school string) {
	if s == nil || s.caches == nil {
		return
	}
	if school == "" {
		s.caches.dirTrees.InvalidateAll()
		return
	}
	s.caches.dirTrees.InvalidateFunc(func(key dirTreeCacheKey) bool {
		return key.school == school
	})
}

func cloneCategoryPage(in CategoryPage) CategoryPage {
	out := CategoryPage{
		Items:      make([]Category, len(in.Items)),
		NextCursor: in.NextCursor,
	}
	for i, c := range in.Items {
		copied := c
		copied.Names = cloneStringMap(c.Names)
		copied.Fields = slices.Clone(c.Fields)
		out.Items[i] = copied
	}
	return out
}

func cloneDirectoryPage(in DirectoryPage) DirectoryPage {
	out := DirectoryPage{
		Items:      make([]Directory, len(in.Items)),
		NextCursor: in.NextCursor,
	}
	for i, d := range in.Items {
		copied := d
		copied.Names = cloneStringMap(d.Names)
		out.Items[i] = copied
	}
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
