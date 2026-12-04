package resources

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
)

const maxListPages = 100
const maxListCursorLength = 2000

type listCursor[T any] struct {
	Position T   `json:"position"`
	Page     int `json:"page"`
}

func listCursorCipher(ctx context.Context, repo Repository) (cipher.AEAD, error) {
	key, err := repo.ListCursorKey(ctx)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrUnavailable
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, ErrUnavailable
	}
	return aead, nil
}

func openListCursor[T any](ctx context.Context, repo Repository, scope, token string) (listCursor[T], error) {
	var cursor listCursor[T]
	if token == "" {
		return cursor, nil
	}
	if len(token) > maxListCursorLength {
		return cursor, ErrInput
	}
	encoded, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil {
		return cursor, ErrInput
	}
	aead, err := listCursorCipher(ctx, repo)
	if err != nil {
		return cursor, err
	}
	data, err := aead.Open(nil, nil, encoded, []byte(scope))
	if err != nil || json.Unmarshal(data, &cursor) != nil || cursor.Page < 1 || cursor.Page >= maxListPages {
		return cursor, ErrInput
	}
	return cursor, nil
}

func sealListCursor[T any](ctx context.Context, repo Repository, scope string, cursor listCursor[T]) (string, error) {
	aead, err := listCursorCipher(ctx, repo)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(cursor)
	if err != nil {
		return "", ErrUnavailable
	}
	return base64.RawURLEncoding.EncodeToString(aead.Seal(nil, nil, data, []byte(scope))), nil
}
