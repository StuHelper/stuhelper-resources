package resources

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
)

const maxListPages = 100
const maxListCursorLength = 2000

type listCursor[T any] struct {
	Position T   `json:"position"`
	Page     int `json:"page"`
}

func listCursorCipher(ctx context.Context, repo Repository) (cipher.AEAD, []byte, error) {
	key, err := repo.ListCursorKey(ctx)
	if err != nil {
		return nil, nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		clear(key)
		return nil, nil, ErrUnavailable
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		clear(key)
		return nil, nil, ErrUnavailable
	}
	return aead, key, nil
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
	aead, key, err := listCursorCipher(ctx, repo)
	if err != nil {
		return cursor, err
	}
	defer clear(key)
	nonceSize := aead.NonceSize()
	if len(encoded) < nonceSize+aead.Overhead() {
		return cursor, ErrInput
	}
	data, err := aead.Open(nil, encoded[:nonceSize], encoded[nonceSize:], []byte(scope))
	if err != nil || json.Unmarshal(data, &cursor) != nil || cursor.Page < 1 || cursor.Page >= maxListPages {
		return cursor, ErrInput
	}
	return cursor, nil
}

func sealListCursor[T any](ctx context.Context, repo Repository, scope string, cursor listCursor[T]) (string, error) {
	aead, key, err := listCursorCipher(ctx, repo)
	if err != nil {
		return "", err
	}
	defer clear(key)
	data, err := json.Marshal(cursor)
	if err != nil {
		return "", ErrUnavailable
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("stuhelper:resources-cursor-nonce\x00"))
	_, _ = mac.Write([]byte(scope))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(data)
	nonce := mac.Sum(nil)[:aead.NonceSize()]
	return base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, data, []byte(scope))), nil
}
