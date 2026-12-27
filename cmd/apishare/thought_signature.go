package main

import "time"

const thoughtSignatureTTL = 30 * 24 * time.Hour

func rememberThoughtSignature(callID, signature string) {
	if db == nil || callID == "" || signature == "" {
		return
	}
	db.Exec(`INSERT INTO thought_signatures(call_id, signature, expires_at) VALUES(?,?,?)
		ON CONFLICT(call_id) DO UPDATE SET signature=excluded.signature, expires_at=excluded.expires_at`,
		callID, signature, time.Now().Add(thoughtSignatureTTL).Unix())
}

func lookupThoughtSignature(callID string) string {
	if db == nil || callID == "" {
		return ""
	}
	var signature string
	var expiresAt int64
	if err := db.QueryRow(`SELECT signature, expires_at FROM thought_signatures WHERE call_id=?`, callID).Scan(&signature, &expiresAt); err != nil {
		return ""
	}
	now := time.Now()
	if expiresAt <= now.Unix() {
		db.Exec(`DELETE FROM thought_signatures WHERE call_id=? AND expires_at<=?`, callID, now.Unix())
		return ""
	}
	db.Exec(`UPDATE thought_signatures SET expires_at=? WHERE call_id=?`, now.Add(thoughtSignatureTTL).Unix(), callID)
	return signature
}
