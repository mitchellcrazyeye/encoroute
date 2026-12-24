package store

import (
	"context"
	"database/sql"
)

// User is a dashboard account.
type User struct {
	ID           string `json:"id"`
	Email        string `json:"email"`
	DisplayName  string `json:"display_name"`
	PasswordHash string `json:"-"`
	Role         string `json:"role"`
	Disabled     bool   `json:"disabled"`
	LastLoginAt  *int64 `json:"last_login_at"`
	CreatedAt    int64  `json:"created_at"`
	UpdatedAt    int64  `json:"updated_at"`
}

const userCols = `id, email, display_name, password_hash, role, disabled, last_login_at, created_at, updated_at`

func scanUser(r scanner) (*User, error) {
	u := &User{}
	err := r.Scan(&u.ID, &u.Email, &u.DisplayName, &u.PasswordHash, &u.Role, &u.Disabled, &u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return u, nil
}

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// CountActiveOwners counts enabled owners; used to stop the last owner being removed.
func (s *Store) CountActiveOwners(ctx context.Context) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = 'owner' AND disabled = 0`).Scan(&n)
	return n, err
}

func (s *Store) CreateUser(ctx context.Context, u *User) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO users (`+userCols+`) VALUES (?,?,?,?,?,?,?,?,?)`,
		u.ID, u.Email, u.DisplayName, u.PasswordHash, u.Role, b2i(u.Disabled), u.LastLoginAt, u.CreatedAt, u.UpdatedAt)
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

func (s *Store) GetUser(ctx context.Context, id string) (*User, error) {
	return scanUser(s.DB.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

func (s *Store) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	return scanUser(s.DB.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE email = ?`, email))
}

func (s *Store) ListUsers(ctx context.Context) ([]*User, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY email`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UpdateUser saves email, display name, role, disabled and password hash.
func (s *Store) UpdateUser(ctx context.Context, u *User) error {
	u.UpdatedAt = NowMS()
	res, err := s.DB.ExecContext(ctx, `UPDATE users SET email = ?, display_name = ?, role = ?, disabled = ?, password_hash = ?, updated_at = ? WHERE id = ?`,
		u.Email, u.DisplayName, u.Role, b2i(u.Disabled), u.PasswordHash, u.UpdatedAt, u.ID)
	if isUnique(err) {
		return ErrConflict
	}
	return affected(res, err)
}

func (s *Store) TouchLogin(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE users SET last_login_at = ? WHERE id = ?`, NowMS(), id)
	return err
}

func (s *Store) DeleteUser(ctx context.Context, id string) error {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id))
}

func affected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
