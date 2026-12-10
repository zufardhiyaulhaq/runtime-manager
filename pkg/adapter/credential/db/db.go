// Package db is a CredentialStore in Postgres, encrypted with AES-256-GCM.
package db

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store keeps refs "db://..." in the credentials table.
type Store struct {
	pool *pgxpool.Pool
	aead cipher.AEAD
}

// New returns a store; key must be 32 bytes.
func New(pool *pgxpool.Pool, key []byte) (*Store, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("credential db: key must be 32 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Store{pool: pool, aead: aead}, nil
}

func (s *Store) Scheme() string { return "db" }

// Get decrypts the value under ref. The ref is the GCM additional data, so a
// row copied to another ref does not decrypt.
func (s *Store) Get(ctx context.Context, ref string) ([]byte, error) {
	var nonce, ct []byte
	err := s.pool.QueryRow(ctx, `SELECT nonce, ciphertext FROM credentials WHERE ref = $1`, ref).Scan(&nonce, &ct)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("credential db: %s not found", ref)
	}
	if err != nil {
		return nil, err
	}
	pt, err := s.aead.Open(nil, nonce, ct, []byte(ref))
	if err != nil {
		return nil, fmt.Errorf("credential db: cannot decrypt %s (wrong key?)", ref)
	}
	return pt, nil
}

// Put encrypts v with a fresh nonce and stores it under ref.
func (s *Store) Put(ctx context.Context, ref string, v []byte) error {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	ct := s.aead.Seal(nil, nonce, v, []byte(ref))
	_, err := s.pool.Exec(ctx, `INSERT INTO credentials (ref, nonce, ciphertext) VALUES ($1, $2, $3)
		ON CONFLICT (ref) DO UPDATE SET nonce = EXCLUDED.nonce, ciphertext = EXCLUDED.ciphertext, updated_at = now()`, ref, nonce, ct)
	return err
}

// Delete removes ref; a missing ref is not an error.
func (s *Store) Delete(ctx context.Context, ref string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM credentials WHERE ref = $1`, ref)
	return err
}
