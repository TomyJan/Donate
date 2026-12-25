package order

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"github.com/TomyJans/Donate/internal/storage"
	"strings"
	"time"
)

type Record struct {
	IsMine    bool      `json:"is_mine"`
	ID        string    `json:"id"`
	Nickname  string    `json:"nickname"`
	AvatarURL string    `json:"avatar_url"`
	AmountFen int64     `json:"amount_fen"`
	Message   string    `json:"message"`
	Province  string    `json:"province"`
	Date      time.Time `json:"date"`
	Status    string    `json:"status"`
}
type Page struct {
	Items []Record `json:"items"`
	Next  string   `json:"next_cursor"`
}
type cursor struct {
	At   int64
	ID   string
	Mine bool
}

func (s *Service) List(ctx context.Context, userID string, mine bool, after string) (Page, error) {
	out := Page{Items: []Record{}}
	var uid []byte
	if userID != "" {
		var e error
		uid, e = storage.ParseID(userID)
		if e != nil {
			return out, ErrForbidden
		}
	}
	where := "o.status='paid' AND o.hidden_order=0"
	date := "COALESCE(o.paid_at,o.created_at)"
	args := []any{}
	if mine {
		if len(uid) == 0 {
			return out, ErrForbidden
		}
		where = "o.user_id=?"
		date = "o.created_at"
		args = append(args, uid)
	}
	if userID != "" && after != "" {
		if len(after) > 512 {
			return out, ErrInvalid
		}
		b, e := base64.RawURLEncoding.DecodeString(after)
		var c cursor
		if e != nil || json.Unmarshal(b, &c) != nil || c.Mine != mine {
			return out, ErrInvalid
		}
		id, e := storage.ParseID(c.ID)
		if e != nil {
			return out, ErrInvalid
		}
		where += " AND (" + date + "<? OR (" + date + "=? AND o.id<?))"
		args = append(args, c.At, c.At, id)
	}
	// Migrated history uses the live public identity; unowned history keeps its imported donor.
	rows, e := s.Store.DB.QueryContext(ctx, "SELECT o.id,COALESCE(o.user_id=?,0),COALESCE(CASE WHEN o.user_id IS NULL OR o.protocol!='legacy' THEN NULLIF(trim(o.donor_nickname, ' '||char(9)||char(10)||char(13)||char(12288)),'') END,i.nickname,'捐赠者'),COALESCE(CASE WHEN o.user_id IS NULL OR o.protocol!='legacy' THEN NULLIF(o.donor_avatar_url,'') END,i.avatar_url,''),o.amount_fen,CASE WHEN o.user_id=? OR o.hidden_message=0 THEN o.message ELSE '' END,COALESCE(l.province,''),"+date+",o.status FROM orders o LEFT JOIN users u ON u.id=o.user_id LEFT JOIN identities i ON i.id=u.public_identity_id LEFT JOIN order_locations l ON l.order_id=o.id WHERE "+where+" ORDER BY "+date+" DESC,o.id DESC LIMIT 11", append([]any{uid, uid}, args...)...)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	for rows.Next() {
		var r Record
		var id []byte
		var at int64
		if e = rows.Scan(&id, &r.IsMine, &r.Nickname, &r.AvatarURL, &r.AmountFen, &r.Message, &r.Province, &at, &r.Status); e != nil {
			return out, e
		}
		r.ID = storage.IDString(id)
		r.Date = time.Unix(at, 0).UTC()
		out.Items = append(out.Items, r)
	}
	if e = rows.Err(); e != nil {
		return out, e
	}
	if len(out.Items) > 10 {
		out.Items = out.Items[:10]
		if userID != "" {
			last := out.Items[9]
			b, _ := json.Marshal(cursor{last.Date.Unix(), last.ID, mine})
			out.Next = base64.RawURLEncoding.EncodeToString(b)
		}
	}
	return out, nil
}

// QualifiedColumns is only used with a fixed internal alias, never request input.
func QualifiedColumns(alias string) string {
	cols := strings.Split(Columns, ",")
	for i := range cols {
		cols[i] = alias + "." + cols[i]
	}
	return strings.Join(cols, ",")
}
