package usage

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// Antigravity keeps each conversation in a SQLite file whose rows hold
// protobuf messages. The field numbers follow T3 Code's
// antigravityUsageReader.ts, which reads the same store.

// message maps a field number to its values: uint64 or []byte.
type message map[uint64][]any

func varint(b []byte) (uint64, []byte, error) {
	var v uint64
	for i, c := range b {
		if i == 10 {
			break
		}
		v |= uint64(c&127) << (7 * i)
		if c < 128 {
			return v, b[i+1:], nil
		}
	}
	return 0, nil, errors.New("bad varint")
}

func parse(b []byte) (message, error) {
	m := message{}
	for len(b) > 0 {
		tag, rest, err := varint(b)
		if err != nil {
			return nil, err
		}
		b = rest
		n := uint64(0)
		switch tag & 7 {
		case 0:
			var v uint64
			if v, b, err = varint(b); err != nil {
				return nil, err
			}
			m[tag>>3] = append(m[tag>>3], v)
			continue
		case 1:
			n = 8
		case 5:
			n = 4
		case 2:
			if n, b, err = varint(b); err != nil {
				return nil, err
			}
		default:
			return nil, errors.New("unknown protobuf wire type")
		}
		if n > uint64(len(b)) {
			return nil, errors.New("truncated protobuf field")
		}
		if tag&7 == 2 {
			m[tag>>3] = append(m[tag>>3], b[:n])
		}
		b = b[n:]
	}
	return m, nil
}

func (m message) num(k uint64) int64 {
	if len(m[k]) > 0 {
		if v, ok := m[k][0].(uint64); ok {
			return int64(v)
		}
	}
	return 0
}

func (m message) bytes(k uint64) []byte {
	if len(m[k]) > 0 {
		b, _ := m[k][0].([]byte)
		return b
	}
	return nil
}

func (m message) sub(k uint64) (message, error) { return parse(m.bytes(k)) }

type record struct {
	model string
	id    int64
	key   string
	Tokens
}

// decode returns the calls in one metadata blob. Steps and generations store
// the same calls under different field numbers.
func decode(b []byte, step bool) ([]record, error) {
	d, err := parse(b)
	if err != nil {
		return nil, err
	}
	use, retry, names, id := uint64(4), uint64(17), []uint64{19, 21}, uint64(3)
	if step {
		use, retry, names, id = 9, 28, []uint64{12, 8}, 1
	} else if d, err = d.sub(1); err != nil {
		return nil, err
	}
	head := d
	if step {
		if head, err = d.sub(24); err != nil {
			return nil, err
		}
	}
	model := ""
	for _, n := range names {
		s := canonical(string(head.bytes(n)))
		if model == "" || !strings.HasPrefix(model, "gemini-") && strings.HasPrefix(s, "gemini-") {
			model = s
		}
	}
	blobs := [][]byte{d.bytes(use)}
	for _, r := range d[retry] {
		if rb, ok := r.([]byte); ok {
			m, err := parse(rb)
			if err != nil {
				return nil, err
			}
			blobs = append(blobs, m.bytes(2))
		}
	}
	var out []record
	for _, u := range blobs {
		if len(u) == 0 {
			continue
		}
		m, err := parse(u)
		if err != nil {
			return nil, err
		}
		r := record{model: model, id: m.num(1), Tokens: Tokens{Fresh: m.num(2), CacheWrite: m.num(4), CacheRead: m.num(5), Output: max(m.num(3), m.num(9)+m.num(10))}}
		if r.id == 0 {
			r.id = head.num(id)
		}
		r.Reasoning = min(r.Output, m.num(9))
		for _, k := range []uint64{11, 12, 7} {
			if s := bytes.TrimSpace(m.bytes(k)); r.key == "" && len(s) > 0 {
				r.key = fmt.Sprintf("%d:%s", k, s)
			}
		}
		if r.Input()+r.Output > 0 {
			out = append(out, r)
		}
	}
	return out, nil
}

func query(db, sql string) ([][]byte, error) {
	c := exec.Command("sqlite3", "-readonly", "-batch", "-cmd", ".timeout 500", db, sql)
	out, err := c.Output()
	if err != nil {
		return nil, fmt.Errorf("sqlite3: %w", err)
	}
	return bytes.Fields(out), nil
}

func (b *book) antigravity(home string) {
	for _, root := range []string{".gemini", ".t3/userdata/providers/antigravity"} {
		walk(filepath.Join(home, root), ".db", func(p string) {
			if filepath.Base(filepath.Dir(p)) != "conversations" {
				return
			}
			if err := b.conversation(p); err != nil {
				b.bad(p, err)
			}
		})
	}
}

func (b *book) conversation(path string) error {
	id := strings.TrimSuffix(filepath.Base(path), ".db")
	// The index beside the folder names each conversation's parent. Without
	// it the call still counts, as the lead's.
	parent, _ := query(filepath.Join(filepath.Dir(filepath.Dir(path)), "conversation_summaries.db"),
		"SELECT 'child' FROM conversation_summaries WHERE conversation_id='"+strings.ReplaceAll(id, "'", "")+"' AND parent_conversation_id<>''")
	helper := len(parent) > 0
	var all []record
	names := map[int64]string{}
	for _, t := range []struct {
		sql  string
		step bool
	}{{"SELECT hex(data) FROM gen_metadata WHERE typeof(data)='blob' ORDER BY rowid", false},
		{"SELECT hex(metadata) FROM steps WHERE typeof(metadata)='blob' ORDER BY rowid", true}} {
		rows, err := query(path, t.sql)
		if err != nil {
			return err
		}
		for _, r := range rows {
			raw := make([]byte, len(r)/2)
			if _, err := hex.Decode(raw, r); err != nil {
				return err
			}
			rs, err := decode(raw, t.step)
			if err != nil {
				return err
			}
			for _, x := range rs {
				if strings.HasPrefix(x.model, "gemini-") {
					names[x.id] = x.model
				}
			}
			all = append(all, rs...)
		}
	}
	seen := map[string]bool{}
	for _, r := range all {
		if r.key != "" {
			if seen[r.key] {
				continue
			}
			seen[r.key] = true
		}
		if !strings.HasPrefix(r.model, "gemini-") && names[r.id] != "" {
			r.model = names[r.id]
		}
		b.call(r.model, helper, r.Tokens)
	}
	if len(all) > 0 {
		b.session(helper)
	}
	return nil
}
