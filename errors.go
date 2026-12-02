package main

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

var obsCodeText = map[int]string{
	203: "Jenis request tidak diisi",
	204: "Jenis request tidak dikenal OBS",
	205: "OBS gagal memproses request",
	207: "OBS belum siap (masih memuat scene collection?)",
	300: "Ada field wajib yang belum diisi",
	301: "Data request tidak diisi",
	400: "Nilai field tidak valid",
	401: "Tipe nilai field salah",
	402: "Nilai di luar batas yang diizinkan",
	403: "Field tidak boleh kosong",
	404: "Terlalu banyak field",
	500: "Output sedang berjalan",
	501: "Output tidak sedang berjalan",
	502: "Output sedang dijeda",
	503: "Output tidak sedang dijeda",
	504: "Output dinonaktifkan",
	505: "Studio Mode sedang aktif",
	506: "Studio Mode tidak aktif",
	600: "Scene atau source tidak ditemukan",
	601: "Nama sudah dipakai",
	602: "Jenis scene/source tidak cocok untuk perintah ini",
	603: "Jumlah item tidak cukup",
	604: "Kondisi scene/source tidak memungkinkan perintah ini",
	605: "Jenis input tidak dikenal",
	606: "Source ini tidak bisa diatur",
	607: "Jenis filter tidak dikenal",
	700: "OBS gagal membuat scene/source",
	701: "OBS gagal menjalankan aksi",
	702: "OBS gagal memproses request",
	703: "OBS tidak bisa melakukan perintah ini sekarang",
}

// UserError adalah kesalahan yang pesannya sudah siap dibaca streamer.
type UserError struct {
	Msg  string
	Hint string
}

func (e *UserError) Error() string {
	if e.Hint != "" {
		return e.Msg + "\nSaran: " + e.Hint
	}
	return e.Msg
}

func userErr(msg string, a ...any) *UserError { return &UserError{Msg: fmt.Sprintf(msg, a...)} }

// FriendlyError menerjemahkan error apa pun menjadi pesan Bahasa Indonesia.
func FriendlyError(err error) string {
	var oe *OBSError
	var nc *ErrNotConnected
	var ue *UserError
	switch {
	case errors.As(err, &ue):
		return ue.Error()
	case errors.As(err, &nc):
		msg := "OBS belum tersambung: " + nc.Status.Message
		if nc.Status.Fix != "" {
			msg += "\nSaran: " + nc.Status.Fix
		}
		return msg
	case errors.As(err, &oe):
		t, ok := obsCodeText[oe.Code]
		if !ok {
			t = "OBS menolak perintah"
		}
		msg := fmt.Sprintf("%s (%s, kode OBS %d)", t, oe.RequestType, oe.Code)
		if oe.Comment != "" {
			msg += ": " + oe.Comment
		}
		return msg
	default:
		return err.Error()
	}
}

// similar mengurutkan kandidat yang mirip dengan name (paling mirip dulu).
func similar(name string, candidates []string, max int) []string {
	type sc struct {
		s string
		d int
	}
	n := strings.ToLower(name)
	var list []sc
	for _, c := range candidates {
		lc := strings.ToLower(c)
		d := levenshtein(n, lc)
		if n != "" && (strings.Contains(lc, n) || strings.Contains(n, lc)) {
			d = 0
		}
		if d <= 3 || d <= len(n)/3 {
			list = append(list, sc{c, d})
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].d < list[j].d })
	var out []string
	for i := 0; i < len(list) && i < max; i++ {
		out = append(out, list[i].s)
	}
	return out
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

func notFoundErr(what, name string, all []string) error {
	e := &UserError{Msg: fmt.Sprintf("%s %q tidak ditemukan.", what, name)}
	if sim := similar(name, all, 3); len(sim) > 0 {
		e.Hint = "mungkin maksudnya: " + quoteJoin(sim)
	} else if len(all) > 0 {
		shown := all
		if len(shown) > 15 {
			shown = shown[:15]
		}
		e.Hint = "yang tersedia: " + quoteJoin(shown)
	}
	return e
}

func quoteJoin(s []string) string {
	q := make([]string, len(s))
	for i, v := range s {
		q[i] = fmt.Sprintf("%q", v)
	}
	return strings.Join(q, ", ")
}

func asOBSError(err error, target **OBSError) bool { return errors.As(err, target) }
