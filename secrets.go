package main

import (
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/base64"
	"errors"
	"os"
	"strings"
)

const (
	credentialAccount = "account.secret"
	credentialProxy   = "proxy.address"
	credentialWebhook = "dingtalk.webhook"
	credentialSigning = "dingtalk.secret"
	credentialCheck   = "checkin.key-check"
)

type secretCodec struct{ aead cipher.AEAD }

func loadSecretCodec(path string) (*secretCodec, error) {
	if path == "" {
		return nil, nil
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("无法读取 CHECKIN_DATA_KEY_FILE")
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(content)))
	if err != nil || len(key) != 32 {
		return nil, errors.New("CHECKIN_DATA_KEY_FILE 需要以 Base64 编码的 32 字节密钥")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &secretCodec{aead}, nil
}

func (s *secretCodec) seal(scope, value string) string {
	if s == nil || value == "" {
		return value
	}
	return base64.StdEncoding.EncodeToString(s.aead.Seal(nil, nil, []byte(value), []byte(scope)))
}

func (s *secretCodec) open(scope, value string) (string, error) {
	if s == nil || value == "" {
		return value, nil
	}
	data, err := base64.StdEncoding.DecodeString(value)
	if err == nil {
		plaintext, err := s.aead.Open(nil, nil, data, []byte(scope))
		if err == nil {
			return string(plaintext), nil
		}
	}
	return "", errors.New("无法验证数据库凭据的加密密钥或内容")
}

func prepareSecrets(db *sql.DB, codec *secretCodec) error {
	var check string
	var scrubPending bool
	if err := db.QueryRow(`SELECT key_check, scrub_pending FROM credential_settings WHERE id = 1`).Scan(&check, &scrubPending); err != nil {
		return err
	}
	if check != "" {
		if err := checkSecretKey(codec, check); err != nil {
			return err
		}
	}
	if codec == nil {
		return nil
	}
	if _, err := db.Exec(`PRAGMA secure_delete = ON`); err != nil {
		return err
	}
	if check == "" {
		if err := encryptExistingCredentials(db, codec); err != nil {
			return err
		}
		scrubPending = true
	}
	if scrubPending {
		if _, err := db.Exec(`VACUUM`); err != nil {
			return err
		}
		var busy, frames, checkpointed int
		if err := db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &checkpointed); err != nil {
			return err
		}
		if busy != 0 {
			return errors.New("SQLite 日志仍在使用，请关闭其他数据库连接后重试")
		}
		_, err := db.Exec(`UPDATE credential_settings SET scrub_pending = 0 WHERE id = 1`)
		return err
	}
	return nil
}

func checkSecretKey(codec *secretCodec, check string) error {
	if codec == nil {
		return errors.New("此数据库已加密，请设置原来的 CHECKIN_DATA_KEY_FILE")
	}
	if value, err := codec.open(credentialCheck, check); err != nil || value != credentialCheck {
		return errors.New("数据库加密密钥不匹配")
	}
	return nil
}

func encryptExistingCredentials(db *sql.DB, codec *secretCodec) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var check string
	if err := tx.QueryRow(`SELECT key_check FROM credential_settings WHERE id = 1`).Scan(&check); err != nil {
		return err
	}
	if check != "" {
		return checkSecretKey(codec, check)
	}
	rows, err := tx.Query(`SELECT id, secret FROM accounts`)
	if err != nil {
		return err
	}
	type credential struct {
		id    int64
		value string
	}
	var accounts []credential
	for rows.Next() {
		var item credential
		if err := rows.Scan(&item.id, &item.value); err != nil {
			rows.Close()
			return err
		}
		accounts = append(accounts, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range accounts {
		if _, err := tx.Exec(`UPDATE accounts SET secret = ? WHERE id = ?`, codec.seal(credentialAccount, item.value), item.id); err != nil {
			return err
		}
	}
	var proxy, webhook, secret string
	if err := tx.QueryRow(`SELECT address FROM proxy_settings WHERE id = 1`).Scan(&proxy); err != nil {
		return err
	}
	if err := tx.QueryRow(`SELECT webhook, secret FROM notification_settings WHERE id = 1`).Scan(&webhook, &secret); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE proxy_settings SET address = ? WHERE id = 1`, codec.seal(credentialProxy, proxy)); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE notification_settings SET webhook = ?, secret = ? WHERE id = 1`,
		codec.seal(credentialWebhook, webhook), codec.seal(credentialSigning, secret)); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE credential_settings SET key_check = ?, scrub_pending = 1 WHERE id = 1`, codec.seal(credentialCheck, credentialCheck)); err != nil {
		return err
	}
	return tx.Commit()
}
