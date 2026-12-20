package main

import (
	"database/sql"

	_ "modernc.org/sqlite"
)

// removePasswordSettings 清除数据库中的密码哈希与全部登录会话（用于 reset-password）。
func removePasswordSettings(dbPath string) {
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return
	}
	defer db.Close()
	_, _ = db.Exec(`DELETE FROM settings WHERE key IN ('auth_password_hash','auth_password_strong')`)
	_, _ = db.Exec(`DELETE FROM auth_sessions`)
}
