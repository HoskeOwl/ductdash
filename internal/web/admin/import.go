package admin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/HoskeOwl/ductdash/internal/backup"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/store"
	"github.com/HoskeOwl/ductdash/internal/yamlio"
)

const (
	pageImport = "admin/import"
	// maxYAML — предел файла настроек.
	maxYAML = 1 << 20
)

// importData — загруженный файл, который ждёт подтверждения. В нём бывают токены каналов,
// поэтому он остаётся в памяти сервера, а не уходит в страницу.
type importData struct {
	name string
	doc  *yamlio.Document
}

// ImportView — страница «Импорт и бэкап».
type ImportView struct {
	Notice  *Notice
	File    string // имя загруженного файла
	Ref     string
	Rev     int64 // версия настроек, с которой сравнивали
	Mode    string
	Error   string
	Invalid []string // ошибки в значениях: применить нельзя
	Changes []ChangeRow
	Preview bool
	Button  string // «Apply 4 changes»
	Warning string // что перезапишется и удалится; пусто — только добавления
}

// ChangeRow — строка разницы.
type ChangeRow struct{ Op, Word, What, Detail string }

var (
	opWords = map[string]string{"add": i18n.K("Will be added"), "change": i18n.K("Will change"), "remove": i18n.K("Will be deleted")}
	kinds   = map[string]string{"section": i18n.K("Section “{name}”"), "card": i18n.K("Card {name}"), "probe": i18n.K("Probe {name}"),
		"block": i18n.K("Probe block “{name}”"), "channel": i18n.K("Channel “{name}”"), "group": i18n.K("Notification group “{name}”")}
	setting = map[string]string{"title": i18n.K("Homepage title"), "timezone": i18n.K("Time zone")}
)

func changeRow(l *i18n.Locale, c yamlio.Change) ChangeRow {
	row := ChangeRow{Op: c.Op, Word: l.T(opWords[c.Op]), Detail: c.Detail}
	if c.Kind == "setting" {
		row.What = l.T(setting[c.Name])
		return row
	}
	name := c.Name
	if c.Kind == "card" && c.Op != "change" {
		_, name, _ = strings.Cut(name, " / ")
	}
	row.What = l.T(kinds[c.Kind], "name", name)
	return row
}

func (h *Handler) importPage(w http.ResponseWriter, r *http.Request) {
	v := ImportView{Mode: string(yamlio.ModeReplace)}
	if r.URL.Query().Get("done") != "" {
		v.Notice = &Notice{Kind: "up", Title: h.loc().T("Settings applied."), Text: h.loc().T("Probes are already using the new settings.")}
	}
	h.Render.Render(w, r, http.StatusOK, pageImport, "admin/import", v)
}

// importPost показывает разницу, а с action=apply применяет её. До этого ничего не меняется.
func (h *Handler) importPost(w http.ResponseWriter, r *http.Request) {
	f, file, err := h.readMultipart(w, r, maxYAML)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	l := h.loc()
	ref := f.Get("ref")
	if f.Get("action") == "cancel" {
		h.imports.drop(ref)
		seeOther(w, r, "/admin/import")
		return
	}
	mode, err := yamlio.ParseMode(f.Get("mode"))
	if err != nil {
		mode = yamlio.ModeReplace
	}
	v := ImportView{Mode: string(mode)}
	bad := func(msg string) {
		v.Error = msg
		h.invalid(w, r, pageImport, "admin/import", v)
	}
	data, ok := h.imports.get(ref)
	switch {
	case file != nil && file.tooBig:
		bad(l.T("The file is larger than 1 MB"))
		return
	case file != nil:
		doc, err := yamlio.Decode(bytes.NewReader(file.data))
		if err != nil {
			bad(l.T("Could not read the file. {reason}", "reason", upperFirst(l.Err(err))))
			return
		}
		h.imports.drop(ref)
		data = &importData{name: filepath.Base(file.name), doc: doc}
		ref = h.imports.put(data)
	case !ok && ref != "":
		bad(l.T("The uploaded file is no longer available. Choose it again"))
		return
	case !ok:
		bad(l.T("Choose a YAML file"))
		return
	}

	in := yamlio.ToSnapshot(data.doc)
	if f.Get("action") == "apply" {
		rev := f.Get("rev")
		// Прежние значения пропадут: без согласия не перезаписываем.
		if cur := h.Config.Get(); fmt.Sprint(cur.Rev) == rev && f.Get("confirm") != "1" {
			next := yamlio.Merge(cur, in, mode)
			if lost := overwritten(l, yamlio.Diff(l, cur, next)); lost != "" && config.Validate(next) == nil {
				h.confirmImport(w, r, lost, []HiddenField{{"ref", ref}, {"rev", rev}, {"mode", string(mode)}, {"action", "apply"}, {"confirm", "1"}})
				return
			}
		}
		_, err := h.update(r.Context(), func(s *config.Snapshot) error {
			if fmt.Sprint(s.Rev) != rev {
				return errStale
			}
			*s = *yamlio.Merge(s, in, mode)
			return nil
		})
		var ve config.ValidationError
		switch {
		case err == nil:
			h.imports.drop(ref)
			seeOther(w, r, "/admin/import?done=1")
			return
		case errors.Is(err, errStale):
			v.Notice = &Notice{Kind: "degraded", Title: l.T("The settings changed while you were reviewing."), Text: l.T("Check the new changes and apply again.")}
		case !errors.As(err, &ve):
			h.fail(w, r, err)
			return
		}
	}

	cur := h.Config.Get()
	next := yamlio.Merge(cur, in, mode)
	v.File, v.Ref, v.Rev, v.Preview = data.name, ref, cur.Rev, true
	diff := yamlio.Diff(l, cur, next)
	for _, c := range diff {
		v.Changes = append(v.Changes, changeRow(l, c))
	}
	v.Warning = overwritten(l, diff)
	v.Button = l.N("Apply {n} change", "Apply {n} changes", len(v.Changes))
	var ve config.ValidationError
	if errors.As(config.Validate(next), &ve) {
		for _, e := range ve {
			v.Invalid = append(v.Invalid, e.Path+": "+l.Msg(e.Msg))
		}
		h.invalid(w, r, pageImport, "admin/import", v)
		return
	}
	w.Header().Set("HX-Push-Url", "false")
	h.Render.Render(w, r, http.StatusOK, pageImport, "admin/import", v)
}

// lostLimit — сколько названий перечислять в предупреждении, остальные считаются.
const lostLimit = 5

// overwritten описывает, что импорт перезапишет и удалит: «Will be overwritten: probe NAS. Will be deleted: card Mail.»
func overwritten(l *i18n.Locale, diff []yamlio.Change) string {
	names := map[string][]string{}
	for _, c := range diff {
		names[c.Op] = append(names[c.Op], lowerFirst(changeRow(l, c).What))
	}
	var out []string
	for _, x := range []struct{ op, word string }{{"change", i18n.K("Will be overwritten: {items}.")}, {"remove", i18n.K("Will be deleted: {items}.")}} {
		list := names[x.op]
		if len(list) == 0 {
			continue
		}
		items := l.List(list)
		if n := len(list) - lostLimit; n > 1 {
			items = l.T("{items} and {n} more", "items", l.List(list[:lostLimit]), "n", n)
		}
		out = append(out, l.T(x.word, "items", items))
	}
	return strings.Join(out, " ")
}

func lowerFirst(s string) string {
	for i, r := range s {
		return strings.ToLower(string(r)) + s[i+len(string(r)):]
	}
	return s
}

func (h *Handler) confirmImport(w http.ResponseWriter, r *http.Request, lost string, hidden []HiddenField) {
	l := h.loc()
	c := Confirm{Title: l.T("Overwrite settings?"), Text: lost + " " + l.T("The previous values will not be kept."),
		Action: "/admin/import", Button: l.T("Overwrite"), Back: "/admin/import", Hidden: hidden}
	h.confirmOver(w, r, "admin/import", c)
}

func (h *Handler) export(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	if err := yamlio.Encode(&buf, yamlio.FromSnapshot(h.Config.Get())); err != nil {
		h.fail(w, r, err)
		return
	}
	attachment(w, "application/yaml; charset=utf-8", "ductdash.yaml")
	_, _ = w.Write(buf.Bytes())
}

func attachment(w http.ResponseWriter, contentType, name string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
}

// backup отдаёт zip: копию базы и каталог icons/. Копия базы сначала пишется во временный файл.
func (h *Handler) backup(w http.ResponseWriter, r *http.Request) {
	dir, err := os.MkdirTemp(h.TempDir, "ductdash-backup-")
	if err != nil {
		h.fail(w, r, fmt.Errorf("backup: %w", err))
		return
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			h.Log.Error("deleting the temporary database copy", "err", err)
		}
	}()
	db := filepath.Join(dir, store.FileName)
	if err := h.Store.Backup(r.Context(), db); err != nil {
		if r.Context().Err() == nil {
			h.fail(w, r, err)
		}
		return
	}
	now := h.Clock.Now().In(h.Config.Get().Settings.Location())
	attachment(w, "application/zip", "ductdash-"+now.Format("2006-01-02-1504")+".zip")
	if err := backup.WriteZip(w, db, h.Icons, now); err != nil && r.Context().Err() == nil {
		// Заголовки уже отправлены: обрываем соединение, чтобы браузер не принял неполный архив.
		h.Log.ErrorContext(r.Context(), "backup", "err", err)
		panic(http.ErrAbortHandler)
	}
}

func contextTimeout(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), d)
}
