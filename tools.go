package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type empty struct{}

// imageResult menandai hasil tool yang berupa gambar.
type imageResult struct {
	Data []byte
	MIME string
	Text string
}

func tokenOf(req *mcp.CallToolRequest) (name, scope string, origin *Origin) {
	if req != nil && req.Extra != nil && req.Extra.TokenInfo != nil {
		ti := req.Extra.TokenInfo
		if n, ok := ti.Extra["name"].(string); ok {
			name = n
		}
		if o, ok := ti.Extra["origin"].(Origin); ok {
			origin = &o
		}
		if len(ti.Scopes) > 0 {
			scope = ti.Scopes[0]
		}
	}
	return
}

// summarizeArgs membuat ringkasan argumen untuk log tanpa nilai rahasia/besar.
func summarizeArgs(in any) string {
	b, err := json.Marshal(in)
	if err != nil {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return ""
	}
	if v, ok := m["content_base64"].(string); ok {
		m["content_base64"] = fmt.Sprintf("<%d karakter>", len(v))
	}
	for k, v := range m {
		if s, ok := v.(string); ok && len(s) > 200 {
			m[k] = s[:200] + "…"
		}
	}
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(m)
	s := strings.TrimSpace(buf.String())
	if s == "{}" {
		return ""
	}
	if len(s) > 600 {
		s = s[:600] + "…"
	}
	return s
}

// addTool mendaftarkan tool dengan cek izin, terjemahan error, dan log aktivitas.
func addTool[In any](s *mcp.Server, b *Bridge, name, desc string, write bool, h func(ctx context.Context, in In) (any, error)) {
	ro := !write
	t := &mcp.Tool{Name: name, Description: desc, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: ro}}
	mcp.AddTool(s, t, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		tokName, scope, origin := tokenOf(req)
		act := Activity{Token: tokName, Tool: name, Args: summarizeArgs(in), Origin: origin}
		fail := func(msg string) (*mcp.CallToolResult, any, error) {
			act.OK, act.Result = false, msg
			b.store.Log(act)
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}, nil, nil
		}
		if write && scope != ScopeFull {
			return fail(fmt.Sprintf("Token %q hanya berizin read, jadi tidak boleh menjalankan %s. Buat token berizin full di dashboard kalau agent ini perlu mengubah OBS.", tokName, name))
		}
		v, err := h(ctx, in)
		if err != nil {
			return fail(FriendlyError(err))
		}
		res := &mcp.CallToolResult{}
		switch r := v.(type) {
		case string:
			res.Content = []mcp.Content{&mcp.TextContent{Text: r}}
			act.Result = r
		case *imageResult:
			res.Content = []mcp.Content{&mcp.TextContent{Text: r.Text}, &mcp.ImageContent{Data: r.Data, MIMEType: r.MIME}}
			act.Result = r.Text
		default:
			out, _ := json.MarshalIndent(v, "", "  ")
			res.Content = []mcp.Content{&mcp.TextContent{Text: string(out)}}
		}
		if len(act.Result) > 300 {
			act.Result = act.Result[:300] + "…"
		}
		act.OK = true
		b.store.Log(act)
		return res, nil, nil
	})
}

// NewMCPServer membuat server MCP dengan semua tool OBS.
func NewMCPServer(b *Bridge) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "obs-bridge", Version: Version}, &mcp.ServerOptions{
		Instructions: "Tool untuk mengatur OBS Studio milik streamer. Lihat dulu keadaan (obs_status, list_scenes, list_sources) sebelum mengubah. " +
			"Setelah mengubah tampilan, cek hasilnya dengan screenshot. Saat OBS sedang live, perubahan pada scene yang tayang ditolak kecuali confirm_live: true; " +
			"lebih aman menyiapkan perubahan di Preview (Studio Mode). Semua pesan error berbahasa Indonesia.",
	})
	registerSceneTools(s, b)
	registerSourceTools(s, b)
	registerFileTools(s, b)
	return s
}

// ---------------- Status & scene ----------------

type SceneIn struct {
	Scene string `json:"scene" jsonschema:"nama scene"`
}

func registerSceneTools(s *mcp.Server, b *Bridge) {
	addTool(s, b, "obs_status", "Ringkasan OBS: versi, scene collection, profile, scene Program/Preview, Studio Mode, status streaming/recording, FPS, CPU, frame terlewat. Juga melaporkan kalau OBS belum tersambung.", false,
		func(ctx context.Context, _ empty) (any, error) { return b.Status(ctx) })

	addTool(s, b, "list_scenes", "Daftar scene sesuai urutan di OBS (atas ke bawah), dengan tanda scene yang sedang di Program dan Preview.", false,
		func(ctx context.Context, _ empty) (any, error) { return b.ListScenes(ctx) })

	addTool(s, b, "list_sources", "Daftar source di satu scene (paling atas dulu): nama, jenis, item_id, tampil/tidak, terkunci/tidak, posisi, ukuran.", false,
		func(ctx context.Context, in SceneIn) (any, error) { return b.ListSources(ctx, in.Scene) })

	type CreateSceneIn struct {
		Name string `json:"name" jsonschema:"nama scene baru"`
	}
	addTool(s, b, "create_scene", "Membuat scene baru. Kalau nama sudah ada, tidak membuat duplikat.", true,
		func(ctx context.Context, in CreateSceneIn) (any, error) {
			name := strings.TrimSpace(in.Name)
			if name == "" {
				return nil, userErr("Nama scene wajib diisi.")
			}
			sl, err := b.scenes(ctx)
			if err != nil {
				return nil, err
			}
			if slices.Contains(sl.Names(), name) {
				return fmt.Sprintf("Scene %q sudah ada, tidak dibuat ulang.", name), nil
			}
			if err := b.obs.Call(ctx, "CreateScene", map[string]any{"sceneName": name}, nil); err != nil {
				return nil, err
			}
			return fmt.Sprintf("Scene %q dibuat.", name), nil
		})

	type RenameIn struct {
		Scene   string `json:"scene" jsonschema:"nama scene sekarang"`
		NewName string `json:"new_name" jsonschema:"nama baru"`
	}
	addTool(s, b, "rename_scene", "Mengganti nama scene.", true,
		func(ctx context.Context, in RenameIn) (any, error) {
			sl, err := b.requireScene(ctx, in.Scene)
			if err != nil {
				return nil, err
			}
			nn := strings.TrimSpace(in.NewName)
			if nn == "" {
				return nil, userErr("Nama baru wajib diisi.")
			}
			if slices.Contains(sl.Names(), nn) {
				return nil, userErr("Nama %q sudah dipakai scene lain.", nn)
			}
			if err := b.obs.Call(ctx, "SetSceneName", map[string]any{"sceneName": in.Scene, "newSceneName": nn}, nil); err != nil {
				return nil, err
			}
			return fmt.Sprintf("Scene %q diganti namanya menjadi %q.", in.Scene, nn), nil
		})

	addTool(s, b, "remove_scene", "Menghapus scene. Scene yang sedang tayang di Program tidak bisa dihapus.", true,
		func(ctx context.Context, in SceneIn) (any, error) {
			sl, err := b.requireScene(ctx, in.Scene)
			if err != nil {
				return nil, err
			}
			if sl.Program == in.Scene {
				return nil, &UserError{Msg: fmt.Sprintf("Scene %q sedang tayang di Program, jadi tidak dihapus.", in.Scene), Hint: "pindah ke scene lain dulu dengan switch_scene."}
			}
			if err := b.obs.Call(ctx, "RemoveScene", map[string]any{"sceneName": in.Scene}, nil); err != nil {
				return nil, err
			}
			return fmt.Sprintf("Scene %q dihapus.", in.Scene), nil
		})

	type DupIn struct {
		Scene   string `json:"scene" jsonschema:"scene yang disalin"`
		NewName string `json:"new_name" jsonschema:"nama scene salinan"`
	}
	addTool(s, b, "duplicate_scene", "Menyalin scene: semua source dipasang lagi (sebagai referensi ke source yang sama) dengan posisi, ukuran, dan visibilitas yang sama.", true,
		func(ctx context.Context, in DupIn) (any, error) {
			sl, err := b.requireScene(ctx, in.Scene)
			if err != nil {
				return nil, err
			}
			nn := strings.TrimSpace(in.NewName)
			if nn == "" {
				return nil, userErr("Nama scene salinan wajib diisi.")
			}
			if slices.Contains(sl.Names(), nn) {
				return nil, userErr("Nama %q sudah dipakai scene lain.", nn)
			}
			items, err := b.rawItems(ctx, in.Scene)
			if err != nil {
				return nil, err
			}
			slices.SortFunc(items, func(a, c rawSceneItem) int { return a.Index - c.Index })
			if err := b.obs.Call(ctx, "CreateScene", map[string]any{"sceneName": nn}, nil); err != nil {
				return nil, err
			}
			for _, it := range items {
				var r struct {
					ID int `json:"sceneItemId"`
				}
				if err := b.obs.Call(ctx, "CreateSceneItem", map[string]any{"sceneName": nn, "sourceName": it.SourceName, "sceneItemEnabled": it.Enabled}, &r); err != nil {
					return nil, fmt.Errorf("scene %q dibuat, tetapi gagal menyalin %q: %s", nn, it.SourceName, FriendlyError(err))
				}
				if err := b.obs.Call(ctx, "SetSceneItemTransform", map[string]any{"sceneName": nn, "sceneItemId": r.ID, "sceneItemTransform": settableTransform(it.Transform)}, nil); err != nil {
					return nil, fmt.Errorf("scene %q dibuat, tetapi gagal menyalin posisi %q: %s", nn, it.SourceName, FriendlyError(err))
				}
				if it.Locked {
					_ = b.obs.Call(ctx, "SetSceneItemLocked", map[string]any{"sceneName": nn, "sceneItemId": r.ID, "sceneItemLocked": true}, nil)
				}
			}
			return fmt.Sprintf("Scene %q disalin menjadi %q dengan %d source.", in.Scene, nn, len(items)), nil
		})

	type SwitchIn struct {
		Scene  string `json:"scene" jsonschema:"scene tujuan"`
		Target string `json:"target,omitempty" jsonschema:"program atau preview; default: preview kalau Studio Mode aktif, program kalau tidak"`
	}
	addTool(s, b, "switch_scene", "Pindah scene ke Program atau Preview, memakai transisi yang sedang aktif.", true,
		func(ctx context.Context, in SwitchIn) (any, error) { return b.SwitchScene(ctx, in.Scene, in.Target) })

	addTool(s, b, "transition_to_program", "Menayangkan scene Preview ke Program (tombol Transition di Studio Mode).", true,
		func(ctx context.Context, _ empty) (any, error) {
			var sm struct {
				Enabled bool `json:"studioModeEnabled"`
			}
			if err := b.obs.Call(ctx, "GetStudioModeEnabled", nil, &sm); err != nil {
				return nil, err
			}
			if !sm.Enabled {
				return nil, &UserError{Msg: "Studio Mode tidak aktif, jadi tidak ada Preview untuk ditayangkan.", Hint: "pakai switch_scene dengan target program."}
			}
			sl, err := b.scenes(ctx)
			if err != nil {
				return nil, err
			}
			if err := b.obs.Call(ctx, "TriggerStudioModeTransition", nil, nil); err != nil {
				return nil, err
			}
			return fmt.Sprintf("Transisi dijalankan: %q ditayangkan ke Program.", sl.Preview), nil
		})

	type transitionList struct {
		Current     string `json:"currentSceneTransitionName"`
		Transitions []struct {
			Name  string `json:"transitionName"`
			Kind  string `json:"transitionKind"`
			Fixed bool   `json:"transitionFixed"`
		} `json:"transitions"`
	}
	getTransitions := func(ctx context.Context) (transitionList, error) {
		var tl transitionList
		err := b.obs.Call(ctx, "GetSceneTransitionList", nil, &tl)
		return tl, err
	}
	addTool(s, b, "list_transitions", "Daftar transisi scene beserta yang sedang aktif dan durasinya.", false,
		func(ctx context.Context, _ empty) (any, error) {
			tl, err := getTransitions(ctx)
			if err != nil {
				return nil, err
			}
			var cur struct {
				Duration *float64 `json:"transitionDuration"`
			}
			if err := b.obs.Call(ctx, "GetCurrentSceneTransition", nil, &cur); err != nil {
				return nil, err
			}
			type tOut struct {
				Name          string `json:"name"`
				Kind          string `json:"kind"`
				Active        bool   `json:"active"`
				FixedDuration bool   `json:"fixed_duration"`
			}
			out := struct {
				Current    string `json:"current"`
				DurationMS *int   `json:"duration_ms,omitempty"`
				List       []tOut `json:"transitions"`
			}{Current: tl.Current, List: []tOut{}}
			if cur.Duration != nil {
				d := int(*cur.Duration)
				out.DurationMS = &d
			}
			for _, t := range tl.Transitions {
				out.List = append(out.List, tOut{t.Name, t.Kind, t.Name == tl.Current, t.Fixed})
			}
			return out, nil
		})

	type SetTransIn struct {
		Name       string `json:"name,omitempty" jsonschema:"nama transisi, misalnya Fade, Cut, atau Move"`
		DurationMS *int   `json:"duration_ms,omitempty" jsonschema:"durasi transisi dalam milidetik (50-20000)"`
	}
	addTool(s, b, "set_transition", "Mengganti transisi aktif dan/atau durasinya.", true,
		func(ctx context.Context, in SetTransIn) (any, error) {
			if in.Name == "" && in.DurationMS == nil {
				return nil, userErr("Isi name, duration_ms, atau keduanya.")
			}
			var msgs []string
			if in.Name != "" {
				tl, err := getTransitions(ctx)
				if err != nil {
					return nil, err
				}
				var names []string
				found := false
				for _, t := range tl.Transitions {
					names = append(names, t.Name)
					if t.Name == in.Name {
						found = true
					}
				}
				if !found {
					e := notFoundErr("Transisi", in.Name, names).(*UserError)
					if strings.EqualFold(in.Name, "move") {
						e.Hint = "transisi Move belum dibuat di OBS. Di panel Scene Transitions klik + → Move, beri nama \"Move\", lalu coba lagi."
					}
					return nil, e
				}
				if err := b.obs.Call(ctx, "SetCurrentSceneTransition", map[string]any{"transitionName": in.Name}, nil); err != nil {
					return nil, err
				}
				msgs = append(msgs, fmt.Sprintf("Transisi aktif sekarang %q.", in.Name))
			}
			if in.DurationMS != nil {
				d := *in.DurationMS
				if d < 50 || d > 20000 {
					return nil, userErr("Durasi harus 50 sampai 20000 ms.")
				}
				if err := b.obs.Call(ctx, "SetCurrentSceneTransitionDuration", map[string]any{"transitionDuration": d}, nil); err != nil {
					return nil, err
				}
				msgs = append(msgs, fmt.Sprintf("Durasi %d ms.", d))
			}
			return strings.Join(msgs, " "), nil
		})

	type PackIn struct {
		BackgroundImage string `json:"background_image,omitempty" jsonschema:"path gambar background di folder aset atau di PC bridge; dipakai di Starting Soon, BRB, Ending"`
		MediashareURL   string `json:"mediashare_url,omitempty" jsonschema:"URL widget Mediashare Saweria"`
		TopupAlertURL   string `json:"topup_alert_url,omitempty" jsonschema:"URL widget Topup Alert Saweria"`
		Title           string `json:"title,omitempty" jsonschema:"judul di scene Starting Soon; default Segera Dimulai"`
		ConfirmLive     bool   `json:"confirm_live,omitempty" jsonschema:"izinkan mengubah scene yang sedang tayang saat live"`
	}
	addTool(s, b, "setup_scene_pack", "Menyiapkan paket scene live: Starting Soon, Live, BRB, Ending, beserta background, teks, dan widget Saweria (Mediashare & Topup Alert) yang dipakai bersama di semua scene. Aman diulang: yang sudah ada diperbarui, tidak digandakan.", true,
		func(ctx context.Context, in PackIn) (any, error) {
			return b.setupScenePack(ctx, in.BackgroundImage, in.MediashareURL, in.TopupAlertURL, in.Title, in.ConfirmLive)
		})
}

var settableTransformKeys = []string{"positionX", "positionY", "rotation", "scaleX", "scaleY", "alignment", "cropLeft", "cropRight", "cropTop", "cropBottom", "cropToBounds"}

func settableTransform(t map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range settableTransformKeys {
		if v, ok := t[k]; ok {
			out[k] = v
		}
	}
	if bt, _ := t["boundsType"].(string); bt != "" && bt != boundsNone && num(t, "boundsWidth") >= 1 && num(t, "boundsHeight") >= 1 {
		out["boundsType"] = bt
		for _, k := range []string{"boundsAlignment", "boundsWidth", "boundsHeight"} {
			if v, ok := t[k]; ok {
				out[k] = v
			}
		}
	} else {
		out["boundsType"] = boundsNone
	}
	return out
}

var packScenes = []string{"Starting Soon", "Live", "BRB", "Ending"}

func (b *Bridge) setupScenePack(ctx context.Context, bg, mediashare, topup, title string, confirm bool) (any, error) {
	for _, sc := range packScenes {
		if err := b.guardScene(ctx, sc, confirm, "menyiapkan ulang scene-nya"); err != nil {
			return nil, err
		}
	}
	if title == "" {
		title = "Segera Dimulai"
	}
	var bgFile string
	if bg != "" {
		p := expandHome(bg)
		if !strings.Contains(bg, "/") {
			if ap, err := b.assetPath(bg); err == nil {
				p = ap
			}
		}
		if fi, err := statFile(p); err != nil || !fi {
			return nil, userErr("Gambar background %q tidak ditemukan. Unggah dulu dengan upload_file, lalu pakai nama atau path-nya.", bg)
		}
		if assetKind(p) != "image" {
			return nil, userErr("Background harus file gambar (%s).", "png/jpg/gif/webp/bmp")
		}
		bgFile = p
	}
	cw, ch, err := b.canvas(ctx)
	if err != nil {
		return nil, err
	}
	var log []string
	sl, err := b.scenes(ctx)
	if err != nil {
		return nil, err
	}
	for _, sc := range packScenes {
		if !slices.Contains(sl.Names(), sc) {
			if err := b.obs.Call(ctx, "CreateScene", map[string]any{"sceneName": sc}, nil); err != nil {
				return nil, err
			}
			log = append(log, fmt.Sprintf("scene %q dibuat", sc))
		}
	}
	texts := map[string]string{"Starting Soon": title, "BRB": "Sebentar lagi kembali", "Ending": "Terima kasih sudah menonton"}
	for _, sc := range []string{"Starting Soon", "BRB", "Ending"} {
		if bgFile != "" {
			id, added, _, err := b.ensureInScene(ctx, sc, "Background", "image_source", map[string]any{"file": bgFile})
			if err != nil {
				return nil, err
			}
			if added {
				if err := b.applyTransform(ctx, sc, id, TransformIn{Preset: "fullscreen"}); err != nil {
					return nil, err
				}
				_ = b.obs.Call(ctx, "SetSceneItemIndex", map[string]any{"sceneName": sc, "sceneItemId": id, "sceneItemIndex": 0}, nil)
				log = append(log, fmt.Sprintf("background dipasang di %q", sc))
			}
		}
		name := "Teks " + sc
		id, added, _, err := b.ensureInScene(ctx, sc, name, "text_ft2_source_v2", defaultTextSettings(texts[sc]))
		if err != nil {
			return nil, err
		}
		if added {
			_ = b.applyTransform(ctx, sc, id, TransformIn{Preset: "center"})
			log = append(log, fmt.Sprintf("teks %q dipasang di %q", texts[sc], sc))
		}
	}
	widgets := []struct{ name, url string }{{"Saweria Mediashare", mediashare}, {"Saweria Topup Alert", topup}}
	for _, w := range widgets {
		if w.url == "" {
			continue
		}
		settings := map[string]any{"url": w.url, "is_local_file": false, "width": int(cw), "height": int(ch)}
		for _, sc := range packScenes {
			_, added, created, err := b.ensureInScene(ctx, sc, w.name, "browser_source", settings)
			if err != nil {
				return nil, err
			}
			if created {
				log = append(log, fmt.Sprintf("widget %q dibuat", w.name))
			} else if added {
				log = append(log, fmt.Sprintf("widget %q dipasang di %q", w.name, sc))
			}
		}
	}
	if len(log) == 0 {
		return "Paket scene sudah lengkap; setting yang diberikan diperbarui, tidak ada yang digandakan.", nil
	}
	return "Paket scene siap: " + strings.Join(log, "; ") + ".", nil
}

func statFile(p string) (bool, error) {
	fi, err := osStat(p)
	if err != nil {
		return false, err
	}
	return fi.Mode().IsRegular(), nil
}

// ---------------- Source ----------------

type SourceIn struct {
	Source string `json:"source" jsonschema:"nama source (input)"`
}

type SceneSourceIn struct {
	Scene  string `json:"scene" jsonschema:"nama scene"`
	Source string `json:"source" jsonschema:"nama source di scene itu"`
}

func registerSourceTools(s *mcp.Server, b *Bridge) {
	type AddIn struct {
		Scene     string         `json:"scene" jsonschema:"scene tujuan"`
		Name      string         `json:"name" jsonschema:"nama source"`
		Kind      string         `json:"kind,omitempty" jsonschema:"image, media, browser, text, color, atau inputKind OBS lain. Boleh kosong kalau memakai ulang source yang sudah ada"`
		File      string         `json:"file,omitempty" jsonschema:"untuk image/media: path file"`
		URL       string         `json:"url,omitempty" jsonschema:"untuk browser: URL halaman"`
		Text      string         `json:"text,omitempty" jsonschema:"untuk text: isi teks"`
		Color     string         `json:"color,omitempty" jsonschema:"untuk color: #RRGGBB atau #RRGGBBAA"`
		Settings  map[string]any `json:"settings,omitempty" jsonschema:"setting OBS tambahan untuk source baru"`
		CreateNew bool           `json:"create_new,omitempty" jsonschema:"paksa membuat source baru walau nama sudah dipakai (akan gagal kalau nama sama)"`
		Hidden    bool           `json:"hidden,omitempty" jsonschema:"tambahkan dalam keadaan tersembunyi"`
		Transform *TransformIn   `json:"transform,omitempty" jsonschema:"posisi/ukuran awal"`
	}
	addTool(s, b, "add_source", "Menambah source ke scene. Kalau source dengan nama itu sudah ada (misalnya di scene lain), source itu dipakai ulang. Kalau belum ada, dibuat baru sesuai kind.", true,
		func(ctx context.Context, in AddIn) (any, error) {
			if _, err := b.requireScene(ctx, in.Scene); err != nil {
				return nil, err
			}
			name := strings.TrimSpace(in.Name)
			if name == "" {
				return nil, userErr("Nama source wajib diisi.")
			}
			existing, _, err := b.findInput(ctx, name)
			if err != nil {
				return nil, err
			}
			if existing != nil && in.CreateNew {
				return nil, &UserError{Msg: fmt.Sprintf("Nama source %q sudah dipakai.", name), Hint: "pakai nama lain, atau hapus create_new supaya source yang ada dipakai ulang."}
			}
			var id int
			var msg string
			if existing != nil {
				items, err := b.rawItems(ctx, in.Scene)
				if err != nil {
					return nil, err
				}
				for _, it := range items {
					if it.SourceName == name {
						return nil, &UserError{Msg: fmt.Sprintf("Source %q sudah ada di scene %q.", name, in.Scene), Hint: "pakai update_source_settings atau set_source_transform untuk mengubahnya."}
					}
				}
				var r struct {
					ID int `json:"sceneItemId"`
				}
				if err := b.obs.Call(ctx, "CreateSceneItem", map[string]any{"sceneName": in.Scene, "sourceName": name, "sceneItemEnabled": !in.Hidden}, &r); err != nil {
					return nil, err
				}
				id = r.ID
				msg = fmt.Sprintf("Source %q yang sudah ada (%s) dipasang di scene %q.", name, existing.Kind, in.Scene)
			} else {
				kind := in.Kind
				if kind == "" {
					return nil, userErr("Source %q belum ada, jadi kind wajib diisi (image, media, browser, text, color).", name)
				}
				inputKind := kind
				if k, ok := friendlyKinds[kind]; ok {
					inputKind = k
				}
				settings := map[string]any{}
				switch kind {
				case "text":
					settings = defaultTextSettings(in.Text)
				case "browser":
					cw, ch, err := b.canvas(ctx)
					if err != nil {
						return nil, err
					}
					settings["width"], settings["height"] = int(cw), int(ch)
					if in.URL != "" {
						settings["url"] = in.URL
						settings["is_local_file"] = false
					}
				case "color":
					cw, ch, err := b.canvas(ctx)
					if err != nil {
						return nil, err
					}
					settings["width"], settings["height"] = int(cw), int(ch)
					if in.Color != "" {
						c, err := parseColor(in.Color)
						if err != nil {
							return nil, err
						}
						settings["color"] = c
					}
				case "image":
					if in.File != "" {
						settings["file"] = expandHome(in.File)
					}
				case "media":
					if in.File != "" {
						settings["is_local_file"] = true
						settings["local_file"] = expandHome(in.File)
					}
				}
				for k, v := range in.Settings {
					settings[k] = v
				}
				var r struct {
					ID int `json:"sceneItemId"`
				}
				if err := b.obs.Call(ctx, "CreateInput", map[string]any{"sceneName": in.Scene, "inputName": name, "inputKind": inputKind, "inputSettings": settings, "sceneItemEnabled": !in.Hidden}, &r); err != nil {
					var oe *OBSError
					if asOBSError(err, &oe) && oe.Code == 605 {
						return nil, &UserError{Msg: fmt.Sprintf("Jenis source %q tidak dikenal OBS.", kind), Hint: "pakai image, media, browser, text, atau color."}
					}
					return nil, err
				}
				id = r.ID
				msg = fmt.Sprintf("Source %s %q dibuat di scene %q.", kind, name, in.Scene)
			}
			if in.Transform != nil {
				if err := b.applyTransform(ctx, in.Scene, id, *in.Transform); err != nil {
					return nil, fmt.Errorf("%s Tetapi posisinya gagal diatur: %s", msg, FriendlyError(err))
				}
			}
			return map[string]any{"message": msg, "item_id": id}, nil
		})

	addTool(s, b, "get_source_settings", "Melihat jenis dan setting sebuah source.", false,
		func(ctx context.Context, in SourceIn) (any, error) {
			if _, err := b.requireInput(ctx, in.Source); err != nil {
				return nil, err
			}
			var r struct {
				Kind     string         `json:"inputKind"`
				Settings map[string]any `json:"inputSettings"`
			}
			if err := b.obs.Call(ctx, "GetInputSettings", map[string]any{"inputName": in.Source}, &r); err != nil {
				return nil, err
			}
			return map[string]any{"source": in.Source, "kind": r.Kind, "settings": r.Settings}, nil
		})

	type UpdIn struct {
		Source      string         `json:"source" jsonschema:"nama source"`
		Settings    map[string]any `json:"settings" jsonschema:"setting yang diubah saja; setting lain tidak berubah"`
		ConfirmLive bool           `json:"confirm_live,omitempty" jsonschema:"izinkan mengubah source yang sedang tayang saat live"`
	}
	addTool(s, b, "update_source_settings", "Mengubah sebagian setting source (setting lain tetap). Lihat dulu dengan get_source_settings.", true,
		func(ctx context.Context, in UpdIn) (any, error) {
			if len(in.Settings) == 0 {
				return nil, userErr("settings kosong, tidak ada yang diubah.")
			}
			if _, err := b.requireInput(ctx, in.Source); err != nil {
				return nil, err
			}
			if err := b.guardSource(ctx, in.Source, in.ConfirmLive, "mengubah setting-nya"); err != nil {
				return nil, err
			}
			if err := b.obs.Call(ctx, "SetInputSettings", map[string]any{"inputName": in.Source, "inputSettings": in.Settings, "overlay": true}, nil); err != nil {
				return nil, err
			}
			keys := make([]string, 0, len(in.Settings))
			for k := range in.Settings {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			return fmt.Sprintf("Setting %s pada %q diperbarui.", strings.Join(keys, ", "), in.Source), nil
		})

	type TextIn struct {
		Source      string `json:"source" jsonschema:"nama source teks"`
		Text        string `json:"text" jsonschema:"isi teks baru"`
		ConfirmLive bool   `json:"confirm_live,omitempty"`
	}
	addTool(s, b, "set_text", "Mengganti isi source teks.", true,
		func(ctx context.Context, in TextIn) (any, error) {
			src, err := b.requireInput(ctx, in.Source)
			if err != nil {
				return nil, err
			}
			if !strings.HasPrefix(src.Kind, "text_") {
				return nil, userErr("Source %q berjenis %s, bukan teks.", in.Source, src.Kind)
			}
			if err := b.guardSource(ctx, in.Source, in.ConfirmLive, "mengganti teksnya"); err != nil {
				return nil, err
			}
			if err := b.obs.Call(ctx, "SetInputSettings", map[string]any{"inputName": in.Source, "inputSettings": map[string]any{"text": in.Text}, "overlay": true}, nil); err != nil {
				return nil, err
			}
			return fmt.Sprintf("Teks %q sekarang: %s", in.Source, in.Text), nil
		})

	type URLIn struct {
		Source      string `json:"source" jsonschema:"nama browser source"`
		URL         string `json:"url" jsonschema:"URL baru"`
		ConfirmLive bool   `json:"confirm_live,omitempty"`
	}
	addTool(s, b, "set_browser_url", "Mengganti URL browser source (misalnya widget Saweria) lalu me-refresh-nya.", true,
		func(ctx context.Context, in URLIn) (any, error) {
			src, err := b.requireInput(ctx, in.Source)
			if err != nil {
				return nil, err
			}
			if src.Kind != "browser_source" {
				return nil, userErr("Source %q berjenis %s, bukan browser source.", in.Source, src.Kind)
			}
			if !strings.HasPrefix(in.URL, "http://") && !strings.HasPrefix(in.URL, "https://") {
				return nil, userErr("URL harus diawali http:// atau https://.")
			}
			if err := b.guardSource(ctx, in.Source, in.ConfirmLive, "mengganti URL-nya"); err != nil {
				return nil, err
			}
			if err := b.obs.Call(ctx, "SetInputSettings", map[string]any{"inputName": in.Source, "inputSettings": map[string]any{"url": in.URL, "is_local_file": false}, "overlay": true}, nil); err != nil {
				return nil, err
			}
			_ = b.obs.Call(ctx, "PressInputPropertiesButton", map[string]any{"inputName": in.Source, "propertyName": "refreshnocache"}, nil)
			return fmt.Sprintf("URL %q diganti dan di-refresh.", in.Source), nil
		})

	type TrIn struct {
		Scene  string `json:"scene" jsonschema:"nama scene"`
		Source string `json:"source" jsonschema:"nama source di scene itu"`
		TransformIn
		ConfirmLive bool `json:"confirm_live,omitempty"`
	}
	addTool(s, b, "set_source_transform", "Mengatur posisi, ukuran, skala, rotasi, crop source. Preset: fullscreen, center, top-left, top-right, bottom-left, bottom-right. Contoh kamera kecil di pojok kanan bawah: preset bottom-right, width 480.", true,
		func(ctx context.Context, in TrIn) (any, error) {
			if in.TransformIn.empty() {
				return nil, userErr("Tidak ada yang diubah. Isi preset, x/y, width/height, scale, rotation, atau crop.")
			}
			it, err := b.findItem(ctx, in.Scene, in.Source)
			if err != nil {
				return nil, err
			}
			if err := b.guardScene(ctx, in.Scene, in.ConfirmLive, "memindahkan source"); err != nil {
				return nil, err
			}
			if err := b.applyTransform(ctx, in.Scene, it.ID, in.TransformIn); err != nil {
				return nil, err
			}
			items, _ := b.rawItems(ctx, in.Scene)
			for _, x := range items {
				if x.ID == it.ID {
					si := toSceneItem(x)
					return fmt.Sprintf("Posisi %q diatur: x=%.0f y=%.0f, ukuran %.0f×%.0f.", in.Source, si.X, si.Y, si.Width, si.Height), nil
				}
			}
			return fmt.Sprintf("Posisi %q diatur.", in.Source), nil
		})

	type VisIn struct {
		Scene       string `json:"scene"`
		Source      string `json:"source"`
		Visible     bool   `json:"visible" jsonschema:"true = tampil, false = sembunyi"`
		ConfirmLive bool   `json:"confirm_live,omitempty"`
	}
	addTool(s, b, "set_source_visible", "Menampilkan atau menyembunyikan source di satu scene.", true,
		func(ctx context.Context, in VisIn) (any, error) {
			if !in.Visible {
				if err := b.guardScene(ctx, in.Scene, in.ConfirmLive, "menyembunyikan source"); err != nil {
					return nil, err
				}
			}
			if err := b.SetVisible(ctx, in.Scene, in.Source, in.Visible); err != nil {
				return nil, err
			}
			if in.Visible {
				return fmt.Sprintf("%q ditampilkan di %q.", in.Source, in.Scene), nil
			}
			return fmt.Sprintf("%q disembunyikan di %q.", in.Source, in.Scene), nil
		})

	type LockIn struct {
		Scene  string `json:"scene"`
		Source string `json:"source"`
		Locked bool   `json:"locked"`
	}
	addTool(s, b, "set_source_locked", "Mengunci atau membuka kunci source di satu scene.", true,
		func(ctx context.Context, in LockIn) (any, error) {
			it, err := b.findItem(ctx, in.Scene, in.Source)
			if err != nil {
				return nil, err
			}
			if err := b.obs.Call(ctx, "SetSceneItemLocked", map[string]any{"sceneName": in.Scene, "sceneItemId": it.ID, "sceneItemLocked": in.Locked}, nil); err != nil {
				return nil, err
			}
			return fmt.Sprintf("%q di %q sekarang %s.", in.Source, in.Scene, map[bool]string{true: "terkunci", false: "tidak terkunci"}[in.Locked]), nil
		})

	type OrderIn struct {
		Scene    string `json:"scene"`
		Source   string `json:"source"`
		Position string `json:"position" jsonschema:"top, bottom, up, down, atau nomor urut dari atas (1 = paling atas)"`
	}
	addTool(s, b, "reorder_source", "Memindahkan urutan source di scene (yang di atas menutupi yang di bawah).", true,
		func(ctx context.Context, in OrderIn) (any, error) {
			it, err := b.findItem(ctx, in.Scene, in.Source)
			if err != nil {
				return nil, err
			}
			items, err := b.rawItems(ctx, in.Scene)
			if err != nil {
				return nil, err
			}
			n := len(items)
			idx := it.Index // 0 = paling bawah
			switch in.Position {
			case "top":
				idx = n - 1
			case "bottom":
				idx = 0
			case "up":
				idx = min(n-1, idx+1)
			case "down":
				idx = max(0, idx-1)
			default:
				var k int
				if _, err := fmt.Sscanf(in.Position, "%d", &k); err != nil || k < 1 || k > n {
					return nil, userErr("position harus top, bottom, up, down, atau angka 1 sampai %d.", n)
				}
				idx = n - k
			}
			if err := b.obs.Call(ctx, "SetSceneItemIndex", map[string]any{"sceneName": in.Scene, "sceneItemId": it.ID, "sceneItemIndex": idx}, nil); err != nil {
				return nil, err
			}
			return fmt.Sprintf("%q sekarang di urutan %d dari atas (dari %d source).", in.Source, n-idx, n), nil
		})

	type RmIn struct {
		Scene       string `json:"scene"`
		Source      string `json:"source"`
		DeleteInput bool   `json:"delete_input,omitempty" jsonschema:"hapus source sepenuhnya dari semua scene; default hanya dikeluarkan dari scene ini"`
		Force       bool   `json:"force,omitempty" jsonschema:"hapus walau source terkunci"`
		ConfirmLive bool   `json:"confirm_live,omitempty"`
	}
	addTool(s, b, "remove_source", "Mengeluarkan source dari satu scene. Dengan delete_input: true, source dihapus sepenuhnya (dari semua scene).", true,
		func(ctx context.Context, in RmIn) (any, error) {
			it, err := b.findItem(ctx, in.Scene, in.Source)
			if err != nil {
				return nil, err
			}
			if it.Locked && !in.Force {
				return nil, &UserError{Msg: fmt.Sprintf("Source %q di %q terkunci, jadi tidak dihapus.", in.Source, in.Scene), Hint: "ulangi dengan force: true kalau memang mau dihapus."}
			}
			if in.DeleteInput {
				if err := b.guardSource(ctx, in.Source, in.ConfirmLive, "menghapusnya"); err != nil {
					return nil, err
				}
			} else if err := b.guardScene(ctx, in.Scene, in.ConfirmLive, "menghapus source"); err != nil {
				return nil, err
			}
			if !in.DeleteInput {
				if err := b.obs.Call(ctx, "RemoveSceneItem", map[string]any{"sceneName": in.Scene, "sceneItemId": it.ID}, nil); err != nil {
					return nil, err
				}
				return fmt.Sprintf("%q dikeluarkan dari scene %q (source-nya masih ada untuk scene lain).", in.Source, in.Scene), nil
			}
			sl, err := b.scenes(ctx)
			if err != nil {
				return nil, err
			}
			var others []string
			for _, sc := range sl.Names() {
				if sc == in.Scene {
					continue
				}
				items, err := b.rawItems(ctx, sc)
				if err != nil {
					continue
				}
				for _, x := range items {
					if x.SourceName == in.Source {
						others = append(others, sc)
						break
					}
				}
			}
			if err := b.obs.Call(ctx, "RemoveInput", map[string]any{"inputName": in.Source}, nil); err != nil {
				var oe *OBSError
				if asOBSError(err, &oe) && oe.Code == 602 {
					return nil, userErr("%q adalah scene/grup, bukan input; hapus dengan remove_scene.", in.Source)
				}
				return nil, err
			}
			msg := fmt.Sprintf("Source %q dihapus sepenuhnya.", in.Source)
			if len(others) > 0 {
				msg += " Scene lain yang ikut kehilangan source ini: " + quoteJoin(others) + "."
			}
			return msg, nil
		})

	// --- Filter ---
	addTool(s, b, "list_filters", "Daftar filter pada sebuah source atau scene.", false,
		func(ctx context.Context, in SourceIn) (any, error) {
			var r struct {
				Filters []struct {
					Name     string         `json:"filterName"`
					Kind     string         `json:"filterKind"`
					Enabled  bool           `json:"filterEnabled"`
					Index    int            `json:"filterIndex"`
					Settings map[string]any `json:"filterSettings"`
				} `json:"filters"`
			}
			if err := b.obs.Call(ctx, "GetSourceFilterList", map[string]any{"sourceName": in.Source}, &r); err != nil {
				return nil, b.sourceNotFound(ctx, err, in.Source)
			}
			type fOut struct {
				Name     string         `json:"name"`
				Kind     string         `json:"kind"`
				Enabled  bool           `json:"enabled"`
				Order    int            `json:"order"`
				Settings map[string]any `json:"settings"`
			}
			out := []fOut{}
			for _, f := range r.Filters {
				out = append(out, fOut{f.Name, f.Kind, f.Enabled, f.Index, f.Settings})
			}
			return out, nil
		})

	type AddFilterIn struct {
		Source   string         `json:"source"`
		Name     string         `json:"name" jsonschema:"nama filter"`
		Kind     string         `json:"kind" jsonschema:"jenis filter OBS, misalnya chroma_key_filter_v2, color_filter_v2, crop_filter, move_source_filter, move_value_filter"`
		Settings map[string]any `json:"settings,omitempty"`
	}
	addTool(s, b, "add_filter", "Menambah filter ke source/scene. Termasuk filter Move Transition (move_source_filter, move_value_filter).", true,
		func(ctx context.Context, in AddFilterIn) (any, error) {
			data := map[string]any{"sourceName": in.Source, "filterName": in.Name, "filterKind": in.Kind}
			if in.Settings != nil {
				data["filterSettings"] = in.Settings
			}
			if err := b.obs.Call(ctx, "CreateSourceFilter", data, nil); err != nil {
				var oe *OBSError
				if asOBSError(err, &oe) && oe.Code == 607 {
					return nil, &UserError{Msg: fmt.Sprintf("Jenis filter %q tidak dikenal OBS.", in.Kind), Hint: "contoh yang umum: chroma_key_filter_v2, color_filter_v2, crop_filter, gain_filter, noise_suppress_filter_v2, move_source_filter, move_value_filter."}
				}
				return nil, b.sourceNotFound(ctx, err, in.Source)
			}
			return fmt.Sprintf("Filter %q (%s) ditambahkan ke %q.", in.Name, in.Kind, in.Source), nil
		})

	type FilterIn struct {
		Source string `json:"source"`
		Name   string `json:"name" jsonschema:"nama filter"`
	}
	type UpdFilterIn struct {
		Source   string         `json:"source"`
		Name     string         `json:"name"`
		Settings map[string]any `json:"settings" jsonschema:"setting yang diubah saja"`
	}
	addTool(s, b, "update_filter", "Mengubah sebagian setting filter.", true,
		func(ctx context.Context, in UpdFilterIn) (any, error) {
			if err := b.obs.Call(ctx, "SetSourceFilterSettings", map[string]any{"sourceName": in.Source, "filterName": in.Name, "filterSettings": in.Settings, "overlay": true}, nil); err != nil {
				return nil, b.sourceNotFound(ctx, err, in.Source)
			}
			return fmt.Sprintf("Filter %q pada %q diperbarui.", in.Name, in.Source), nil
		})
	addTool(s, b, "remove_filter", "Menghapus filter dari source/scene.", true,
		func(ctx context.Context, in FilterIn) (any, error) {
			if err := b.obs.Call(ctx, "RemoveSourceFilter", map[string]any{"sourceName": in.Source, "filterName": in.Name}, nil); err != nil {
				return nil, b.sourceNotFound(ctx, err, in.Source)
			}
			return fmt.Sprintf("Filter %q dihapus dari %q.", in.Name, in.Source), nil
		})
	type FilterEnIn struct {
		Source  string `json:"source"`
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}
	addTool(s, b, "set_filter_enabled", "Menyalakan atau mematikan filter.", true,
		func(ctx context.Context, in FilterEnIn) (any, error) {
			if err := b.obs.Call(ctx, "SetSourceFilterEnabled", map[string]any{"sourceName": in.Source, "filterName": in.Name, "filterEnabled": in.Enabled}, nil); err != nil {
				return nil, b.sourceNotFound(ctx, err, in.Source)
			}
			return fmt.Sprintf("Filter %q pada %q %s.", in.Name, in.Source, map[bool]string{true: "dinyalakan", false: "dimatikan"}[in.Enabled]), nil
		})

	// --- Audio ---
	addTool(s, b, "list_audio", "Daftar source yang punya audio beserta volume (dB) dan status mute.", false,
		func(ctx context.Context, _ empty) (any, error) {
			ins, err := b.inputs(ctx)
			if err != nil {
				return nil, err
			}
			type aOut struct {
				Name  string  `json:"name"`
				Kind  string  `json:"kind"`
				DB    float64 `json:"volume_db"`
				Pct   float64 `json:"volume_percent"`
				Muted bool    `json:"muted"`
			}
			out := []aOut{}
			for _, in := range ins {
				var v struct {
					Mul float64 `json:"inputVolumeMul"`
					DB  float64 `json:"inputVolumeDb"`
				}
				if err := b.obs.Call(ctx, "GetInputVolume", map[string]any{"inputName": in.Name}, &v); err != nil {
					continue // bukan source audio
				}
				var m struct {
					Muted bool `json:"inputMuted"`
				}
				_ = b.obs.Call(ctx, "GetInputMute", map[string]any{"inputName": in.Name}, &m)
				db := v.DB
				if math.IsInf(db, -1) || db < -100 {
					db = -100
				}
				out = append(out, aOut{in.Name, in.Kind, round1(db), round1(v.Mul * 100), m.Muted})
			}
			return out, nil
		})

	type VolIn struct {
		Source  string   `json:"source"`
		DB      *float64 `json:"db,omitempty" jsonschema:"volume dalam dB, -100 sampai 0"`
		Percent *float64 `json:"percent,omitempty" jsonschema:"volume dalam persen, 0 sampai 100"`
	}
	addTool(s, b, "set_volume", "Mengatur volume source audio (dB atau persen). Di atas 0 dB / 100% ditolak supaya suara tidak pecah.", true,
		func(ctx context.Context, in VolIn) (any, error) {
			if (in.DB == nil) == (in.Percent == nil) {
				return nil, userErr("Isi salah satu: db atau percent.")
			}
			if _, err := b.requireInput(ctx, in.Source); err != nil {
				return nil, err
			}
			data := map[string]any{"inputName": in.Source}
			var desc string
			if in.DB != nil {
				if *in.DB > 0 {
					return nil, userErr("Volume di atas 0 dB ditolak supaya suara tidak pecah.")
				}
				data["inputVolumeDb"] = max(*in.DB, -100)
				desc = fmt.Sprintf("%.1f dB", *in.DB)
			} else {
				if *in.Percent > 100 || *in.Percent < 0 {
					return nil, userErr("Persen volume harus 0 sampai 100.")
				}
				data["inputVolumeMul"] = *in.Percent / 100
				desc = fmt.Sprintf("%.0f%%", *in.Percent)
			}
			if err := b.obs.Call(ctx, "SetInputVolume", data, nil); err != nil {
				var oe *OBSError
				if asOBSError(err, &oe) && oe.Code == 604 {
					return nil, userErr("Source %q tidak punya audio.", in.Source)
				}
				return nil, err
			}
			return fmt.Sprintf("Volume %q diatur ke %s.", in.Source, desc), nil
		})

	type MuteIn struct {
		Source string `json:"source"`
		State  string `json:"state" jsonschema:"on (mute), off (bunyikan), atau toggle"`
	}
	addTool(s, b, "set_mute", "Mute, unmute, atau toggle source audio.", true,
		func(ctx context.Context, in MuteIn) (any, error) {
			if _, err := b.requireInput(ctx, in.Source); err != nil {
				return nil, err
			}
			var err error
			switch in.State {
			case "on":
				err = b.obs.Call(ctx, "SetInputMute", map[string]any{"inputName": in.Source, "inputMuted": true}, nil)
			case "off":
				err = b.obs.Call(ctx, "SetInputMute", map[string]any{"inputName": in.Source, "inputMuted": false}, nil)
			case "toggle":
				err = b.obs.Call(ctx, "ToggleInputMute", map[string]any{"inputName": in.Source}, nil)
			default:
				return nil, userErr(`state harus "on", "off", atau "toggle".`)
			}
			if err != nil {
				var oe *OBSError
				if asOBSError(err, &oe) && oe.Code == 604 {
					return nil, userErr("Source %q tidak punya audio.", in.Source)
				}
				return nil, err
			}
			var m struct {
				Muted bool `json:"inputMuted"`
			}
			_ = b.obs.Call(ctx, "GetInputMute", map[string]any{"inputName": in.Source}, &m)
			return fmt.Sprintf("%q sekarang %s.", in.Source, map[bool]string{true: "di-mute", false: "berbunyi"}[m.Muted]), nil
		})
}

// sourceNotFound mengganti error 600 dengan saran nama yang mirip.
func (b *Bridge) sourceNotFound(ctx context.Context, err error, name string) error {
	var oe *OBSError
	if !asOBSError(err, &oe) || oe.Code != 600 {
		return err
	}
	var names []string
	if ins, e := b.inputs(ctx); e == nil {
		for _, in := range ins {
			names = append(names, in.Name)
		}
	}
	if sl, e := b.scenes(ctx); e == nil {
		names = append(names, sl.Names()...)
	}
	if !slices.Contains(names, name) {
		return notFoundErr("Source", name, names)
	}
	return err
}

// ---------------- File, screenshot, request mentah ----------------

var dangerousRequests = []string{
	"StopStream", "ToggleStream", "StopRecord", "ToggleRecord", "StopOutput", "ToggleOutput",
	"SetCurrentSceneCollection", "CreateSceneCollection", "SetCurrentProfile", "CreateProfile", "RemoveProfile",
	"SetProfileParameter", "SetStreamServiceSettings", "SetRecordDirectory", "StopReplayBuffer", "ToggleReplayBuffer",
	"StopVirtualCam", "ToggleVirtualCam",
}

func registerFileTools(s *mcp.Server, b *Bridge) {
	addTool(s, b, "upload_file", "Memasukkan file (gambar, video, audio, HTML) ke folder aset OBS dari path di PC bridge, URL http/https, atau content_base64 (dari komputer lain, maks 20 MB). "+
		"Kalau scene dan source_name diisi, file langsung dipasang: source yang ada diganti filenya, atau source baru dibuat sesuai jenis file. Ekstensi: "+supportedExts()+".", true,
		func(ctx context.Context, in UploadIn) (any, error) { return b.Upload(ctx, in) })

	addTool(s, b, "list_assets", "Daftar file di folder aset: nama, path, ukuran, jenis, tanggal, dan source yang memakainya.", false,
		func(ctx context.Context, _ empty) (any, error) {
			list, known, err := b.ListAssets(ctx)
			if err != nil {
				return nil, err
			}
			out := map[string]any{"folder": b.cfg.AssetDir, "files": list}
			if !known {
				out["note"] = "OBS belum tersambung, jadi kolom used_by belum bisa diisi."
			}
			return out, nil
		})

	type DelIn struct {
		Name string `json:"name" jsonschema:"nama file di folder aset"`
	}
	addTool(s, b, "delete_asset", "Menghapus file dari folder aset. Ditolak kalau file masih dipakai source.", true,
		func(ctx context.Context, in DelIn) (any, error) {
			if err := b.DeleteAsset(ctx, in.Name); err != nil {
				return nil, err
			}
			return fmt.Sprintf("File %q dihapus.", in.Name), nil
		})

	type ShotIn struct {
		Source string `json:"source,omitempty" jsonschema:"nama scene atau source; default scene di Program"`
		Width  int    `json:"width,omitempty" jsonschema:"lebar gambar dalam piksel, default 960"`
	}
	addTool(s, b, "screenshot", "Mengambil gambar scene atau source untuk memeriksa hasil perubahan.", false,
		func(ctx context.Context, in ShotIn) (any, error) {
			img, src, err := b.Screenshot(ctx, in.Source, in.Width)
			if err != nil {
				return nil, err
			}
			return &imageResult{Data: img, MIME: "image/jpeg", Text: fmt.Sprintf("Screenshot %q.", src)}, nil
		})

	type RawIn struct {
		RequestType string         `json:"request_type" jsonschema:"nama request obs-websocket, misalnya GetHotkeyList"`
		RequestData map[string]any `json:"request_data,omitempty"`
		Confirm     bool           `json:"confirm,omitempty" jsonschema:"wajib true untuk request berbahaya (menghentikan stream/recording, mengganti profile/scene collection)"`
	}
	addTool(s, b, "obs_request", "Memanggil request obs-websocket 5 apa pun yang belum punya tool sendiri. Dokumentasi: https://github.com/obsproject/obs-websocket/blob/master/docs/generated/protocol.md#requests. Hanya untuk token full.", true,
		func(ctx context.Context, in RawIn) (any, error) {
			if in.RequestType == "" {
				return nil, userErr("request_type wajib diisi.")
			}
			if slices.Contains(dangerousRequests, in.RequestType) && !in.Confirm {
				return nil, &UserError{Msg: fmt.Sprintf("%s bisa menghentikan siaran/rekaman atau mengganti setup OBS, jadi ditolak.", in.RequestType), Hint: "tanyakan dulu ke streamer, lalu ulangi dengan confirm: true."}
			}
			var out json.RawMessage
			if err := b.obs.Call(ctx, in.RequestType, in.RequestData, &out); err != nil {
				return nil, err
			}
			if len(out) == 0 {
				return fmt.Sprintf("%s berhasil (tanpa data balasan).", in.RequestType), nil
			}
			return out, nil
		})
}
