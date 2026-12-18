package admin

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/store"
	"github.com/HoskeOwl/ductdash/internal/web/public"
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
	Button  string // «Применить 4 изменения»
	Warning string // что перезапишется и удалится; пусто — только добавления
}

// ChangeRow — строка разницы.
type ChangeRow struct{ Op, Word, What, Detail string }

var (
	opWords = map[string]string{"add": "Добавится", "change": "Изменится", "remove": "Удалится"}
	kinds   = map[string]string{"раздел": "Раздел", "карточка": "Карточка", "проба": "Проба", "канал": "Канал", "группа": "Группа"}
	setting = map[string]string{"title": "Заголовок главной", "timezone": "Часовой пояс"}
)

func changeRow(c yamlio.Change) ChangeRow {
	row := ChangeRow{Op: c.Op, Word: opWords[c.Op], Detail: c.Detail}
	switch {
	case c.Kind == "настройка":
		row.What = setting[c.Name]
	case c.Kind == "карточка":
		_, name, _ := strings.Cut(c.Name, " / ")
		row.What = "Карточка " + name
		if c.Op == "change" {
			row.What = "Карточка " + c.Name
		}
	case c.Kind == "проба":
		row.What = "Проба " + c.Name
	default:
		row.What = kinds[c.Kind] + " «" + c.Name + "»"
	}
	return row
}

func (h *Handler) importPage(w http.ResponseWriter, r *http.Request) {
	v := ImportView{Mode: string(yamlio.ModeReplace)}
	if r.URL.Query().Get("done") != "" {
		v.Notice = &Notice{Kind: "up", Title: "Настройки применены.", Text: "Пробы уже работают по-новому."}
	}
	h.Render.Render(w, r, http.StatusOK, pageImport, "admin/import", v)
}

// importPost показывает разницу, а с action=apply применяет её. До этого ничего не меняется.
func (h *Handler) importPost(w http.ResponseWriter, r *http.Request) {
	f, file, err := readMultipart(w, r, maxYAML)
	if err != nil {
		h.fail(w, r, err)
		return
	}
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
		bad("Файл больше 1 МБ")
		return
	case file != nil:
		doc, err := yamlio.Decode(bytes.NewReader(file.data))
		if err != nil {
			bad("Файл не прочитан. " + upperFirst(err.Error()))
			return
		}
		h.imports.drop(ref)
		data = &importData{name: filepath.Base(file.name), doc: doc}
		ref = h.imports.put(data)
	case !ok && ref != "":
		bad("Загруженный файл уже забыт. Выберите его ещё раз")
		return
	case !ok:
		bad("Выберите файл YAML")
		return
	}

	in := yamlio.ToSnapshot(data.doc)
	if f.Get("action") == "apply" {
		rev := f.Get("rev")
		// Прежние значения пропадут: без согласия не перезаписываем.
		if cur := h.Config.Get(); fmt.Sprint(cur.Rev) == rev && f.Get("confirm") != "1" {
			next := yamlio.Merge(cur, in, mode)
			if lost := overwritten(yamlio.Diff(cur, next)); lost != "" && config.Validate(next) == nil {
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
			v.Notice = &Notice{Kind: "degraded", Title: "Настройки изменились, пока вы смотрели.", Text: "Проверьте новую разницу и примените ещё раз."}
		case !errors.As(err, &ve):
			h.fail(w, r, err)
			return
		}
	}

	cur := h.Config.Get()
	next := yamlio.Merge(cur, in, mode)
	v.File, v.Ref, v.Rev, v.Preview = data.name, ref, cur.Rev, true
	diff := yamlio.Diff(cur, next)
	for _, c := range diff {
		v.Changes = append(v.Changes, changeRow(c))
	}
	v.Warning = overwritten(diff)
	n := len(v.Changes)
	v.Button = fmt.Sprintf("Применить %d %s", n, public.Plural(n, "изменение", "изменения", "изменений"))
	var ve config.ValidationError
	if errors.As(config.Validate(next), &ve) {
		for _, e := range ve {
			v.Invalid = append(v.Invalid, e.Path+": "+e.Msg)
		}
		h.invalid(w, r, pageImport, "admin/import", v)
		return
	}
	w.Header().Set("HX-Push-Url", "false")
	h.Render.Render(w, r, http.StatusOK, pageImport, "admin/import", v)
}

// lostLimit — сколько названий перечислять в предупреждении, остальные считаются.
const lostLimit = 5

// overwritten описывает, что импорт перезапишет и удалит: «Перезапишется: Проба NAS. Удалится: Карточка Почта.»
func overwritten(diff []yamlio.Change) string {
	names := map[string][]string{}
	for _, c := range diff {
		names[c.Op] = append(names[c.Op], lowerFirst(changeRow(c).What))
	}
	var out []string
	for _, x := range []struct{ op, word string }{{"change", "Перезапишется"}, {"remove", "Удалится"}} {
		list := names[x.op]
		if len(list) == 0 {
			continue
		}
		more := ""
		if n := len(list) - lostLimit; n > 1 {
			list, more = list[:lostLimit], fmt.Sprintf(" и ещё %d", n)
		}
		out = append(out, x.word+": "+strings.Join(list, ", ")+more+".")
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
	c := Confirm{Title: "Перезаписать настройки?", Text: lost + " Прежние значения не сохранятся.",
		Action: "/admin/import", Button: "Перезаписать", Back: "/admin/import", Hidden: hidden}
	h.confirmOver(w, r, "admin/import", c)
}

func (h *Handler) export(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	if err := yamlio.Encode(&buf, yamlio.FromSnapshot(h.Config.Get())); err != nil {
		h.fail(w, r, err)
		return
	}
	attachment(w, "application/yaml; charset=utf-8", "homewatch.yaml")
	_, _ = w.Write(buf.Bytes())
}

func attachment(w http.ResponseWriter, contentType, name string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
}

// backup отдаёт zip: копию базы и каталог icons/. Копия базы сначала пишется во временный файл.
func (h *Handler) backup(w http.ResponseWriter, r *http.Request) {
	dir, err := os.MkdirTemp(h.TempDir, "homewatch-backup-")
	if err != nil {
		h.fail(w, r, fmt.Errorf("бэкап: %w", err))
		return
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			h.Log.Error("удаление временной копии базы", "err", err)
		}
	}()
	db := filepath.Join(dir, store.FileName)
	if err := h.Store.Backup(r.Context(), db); err != nil {
		if r.Context().Err() == nil {
			h.fail(w, r, err)
		}
		return
	}
	names, err := h.Icons.Files()
	if err != nil {
		h.fail(w, r, fmt.Errorf("бэкап: %w", err))
		return
	}
	now := h.Clock.Now().In(h.Config.Get().Settings.Location())
	attachment(w, "application/zip", "homewatch-"+now.Format("2006-01-02-1504")+".zip")
	if err := writeBackup(w, db, h.Icons.Path, names, now); err != nil && r.Context().Err() == nil {
		// Заголовки уже отправлены: обрываем соединение, чтобы браузер не принял неполный архив.
		h.Log.ErrorContext(r.Context(), "бэкап", "err", err)
		panic(http.ErrAbortHandler)
	}
}

func writeBackup(w io.Writer, db string, iconPath func(string) (string, bool), names []string, now time.Time) error {
	zw := zip.NewWriter(w)
	add := func(name, path string) error {
		src, err := os.Open(path)
		if err != nil {
			return err
		}
		defer src.Close()
		dst, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: now})
		if err != nil {
			return err
		}
		_, err = io.Copy(dst, src)
		return err
	}
	if err := add(store.FileName, db); err != nil {
		return err
	}
	for _, n := range names {
		p, ok := iconPath(n)
		if !ok {
			continue
		}
		// Иконку могли удалить, пока копировалась база.
		if err := add("icons/"+n, p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return zw.Close()
}

func contextTimeout(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), d)
}
