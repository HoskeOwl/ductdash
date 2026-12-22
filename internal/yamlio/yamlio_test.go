package yamlio

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/store"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "hw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func decodeFile(t *testing.T, name string) *Document {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	doc, err := Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func exportYAML(t *testing.T, st *store.Store) string {
	t.Helper()
	snap, err := st.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Encode(&buf, FromSnapshot(snap)); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// An export right after an import gives the same settings, and importing the export again changes nothing.
func TestRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	changes, err := Import(ctx, st, decodeFile(t, "full.yaml"), ModeMerge)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) == 0 {
		t.Fatal("импорт в пустую базу не дал изменений")
	}
	first := exportYAML(t, st)

	// The same export into a clean database.
	st2 := openStore(t)
	doc, err := Decode(strings.NewReader(first))
	if err != nil {
		t.Fatalf("экспорт не читается: %v\n%s", err, first)
	}
	if _, err := Import(ctx, st2, doc, ModeReplace); err != nil {
		t.Fatal(err)
	}
	if second := exportYAML(t, st2); second != first {
		t.Fatalf("экспорт после повторного импорта отличается:\n--- первый\n%s\n--- второй\n%s", first, second)
	}

	// Importing the same file again changes nothing in either mode.
	for _, mode := range []Mode{ModeMerge, ModeReplace} {
		ch, err := Import(ctx, st, decodeFile(t, "full.yaml"), mode)
		if err != nil {
			t.Fatal(err)
		}
		if len(ch) != 0 {
			t.Errorf("%s: повторный импорт дал изменения: %v", mode, ch)
		}
	}

	// The values from the file reached the snapshot.
	snap, _ := st.LoadSnapshot(ctx)
	if snap.Settings.Title != "Домашний сервер" || snap.Settings.Timezone != "Europe/Moscow" {
		t.Errorf("settings = %+v", snap.Settings)
	}
	if len(snap.Sections) != 2 || len(snap.Sections[0].Cards) != 2 || snap.Sections[1].Cards[0].Name != "Jellyfin" {
		t.Fatalf("разделы = %+v", snap.Sections)
	}
	p := snap.Probes[0]
	if p.HTTP == nil || p.HTTP.DegradedMS != 1500 || *p.HTTP.MaxRedirects != 3 || p.HTTP.SuccessCodes != "200-209" ||
		p.IntervalS != 60 || p.TimeoutMS != 5000 || p.FailThreshold != 3 || strings.Join(p.Notify, ",") != "admin,family" {
		t.Errorf("проба HTTP = %+v %+v", p, p.HTTP)
	}
	if len(snap.Blocks) != 2 || snap.Blocks[0].Name != "Сеть" || p.Block != "Медиа" || snap.Probes[1].Block != "" {
		t.Errorf("блоки %+v, проба в %q", snap.Blocks, p.Block)
	}
	g := snap.Probes[1]
	if g.GRPC == nil || strings.Join(g.GRPC.SuccessCodes, ",") != "OK" || g.IntervalS != 30 {
		t.Errorf("проба gRPC = %+v %+v", g, g.GRPC)
	}
	if snap.Groups[0].RemindEvery != 3600 || snap.Groups[0].QuietMode != "silent" {
		t.Errorf("группа = %+v", snap.Groups[0])
	}
}

func TestMergeKeepsIDsAndOthers(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	if _, err := Import(ctx, st, decodeFile(t, "full.yaml"), ModeMerge); err != nil {
		t.Fatal(err)
	}
	before, _ := st.LoadSnapshot(ctx)

	part := `version: 1
dashboard:
  sections:
    - name: Медиа
      cards:
        - name: Jellyfin
          url: https://jf.home.lan
        - name: Immich
          url: https://immich.home.lan
    - name: Закладки
      cards:
        - name: Почта
          url: https://mail.example.com
`
	doc, err := Decode(strings.NewReader(part))
	if err != nil {
		t.Fatal(err)
	}
	changes, err := Import(ctx, st, doc, ModeMerge)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, c := range changes {
		got[c.String()] = true
	}
	for _, want := range []string{"~ card Медиа / Jellyfin", "+ card Медиа / Immich", "+ section Закладки", "+ card Закладки / Почта"} {
		if !got[want] {
			t.Errorf("нет изменения %q в %v", want, changes)
		}
	}
	after, _ := st.LoadSnapshot(ctx)
	if after.Settings.Title != "Домашний сервер" {
		t.Errorf("merge без title стёр заголовок: %q", after.Settings.Title)
	}
	if len(after.Sections) != 3 || after.Sections[0].Name != "Данные" || after.Sections[2].Name != "Закладки" {
		t.Fatalf("разделы после merge: %+v", after.Sections)
	}
	if before.Sections[1].Cards[0].ID != after.Sections[1].Cards[0].ID {
		t.Errorf("id карточки Jellyfin поменялся: %d → %d", before.Sections[1].Cards[0].ID, after.Sections[1].Cards[0].ID)
	}
	if len(after.Probes) != 2 || len(after.Groups) != 2 {
		t.Errorf("merge удалил пробы или группы: %d, %d", len(after.Probes), len(after.Groups))
	}

	// replace keeps only what is in the file.
	if _, err := Import(ctx, st, doc, ModeReplace); err != nil {
		t.Fatal(err)
	}
	repl, _ := st.LoadSnapshot(ctx)
	if len(repl.Sections) != 2 || len(repl.Probes) != 0 || len(repl.Channels) != 0 || repl.Settings.Title != "" {
		t.Errorf("replace: %+v", repl)
	}
	if repl.Sections[0].Cards[0].ID != before.Sections[1].Cards[0].ID {
		t.Errorf("replace сменил id совпавшей карточки")
	}
}

// TestImportBlocks checks that reordering blocks and probes is visible in the diff, and a file without blocks does not erase them.
func TestImportBlocks(t *testing.T) {
	probe := func(name, block string) config.Probe {
		return config.Probe{Name: name, Type: config.ProbeHTTP, Target: "https://x.lan", Block: block}
	}
	cur := &config.Snapshot{Blocks: []config.Block{{ID: 1, Name: "A"}, {ID: 2, Name: "B"}},
		Probes: []config.Probe{probe("a1", "A"), probe("a2", "A"), probe("b1", "B"), probe("x", "")}}
	tests := []struct {
		name string
		in   *config.Snapshot
		mode Mode
		want string
	}{
		{"те же настройки", cur, ModeReplace, ""},
		{"порядок проб", &config.Snapshot{Blocks: cur.Blocks, Probes: []config.Probe{probe("a2", "A"), probe("a1", "A"), probe("b1", "B"), probe("x", "")}}, ModeReplace,
			"~ probe a2, ~ probe a1"},
		{"порядок между блоками не важен", &config.Snapshot{Blocks: cur.Blocks, Probes: []config.Probe{probe("x", ""), probe("b1", "B"), probe("a1", "A"), probe("a2", "A")}}, ModeReplace, ""},
		{"порядок блоков", &config.Snapshot{Blocks: []config.Block{{Name: "B"}, {Name: "A"}}, Probes: cur.Probes}, ModeReplace, "~ block B, ~ block A"},
		{"удаление соседа — не перестановка", &config.Snapshot{Blocks: cur.Blocks, Probes: cur.Probes[1:]}, ModeReplace, "- probe a1"},
		{"другой блок", &config.Snapshot{Blocks: cur.Blocks, Probes: []config.Probe{probe("a1", "A"), probe("a2", "B")}}, ModeMerge, "~ probe a2"},
		{"файл без блоков, merge", &config.Snapshot{Probes: []config.Probe{probe("a1", "")}}, ModeMerge, ""},
		{"новый блок, merge", &config.Snapshot{Blocks: []config.Block{{Name: "C"}}, Probes: []config.Probe{probe("n", "C")}}, ModeMerge, "+ block C, + probe n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, c := range Diff(nil, cur, Merge(cur, tt.in, tt.mode)) {
				got = append(got, c.String())
				if c.Detail == "" {
					t.Errorf("%s без подробностей", c)
				}
			}
			if s := strings.Join(got, ", "); s != tt.want {
				t.Errorf("получено %q, ожидалось %q", s, tt.want)
			}
		})
	}
}

func TestInvalidImportChangesNothing(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	if _, err := Import(ctx, st, decodeFile(t, "full.yaml"), ModeMerge); err != nil {
		t.Fatal(err)
	}
	before := exportYAML(t, st)
	bad := `version: 1
dashboard:
  sections:
    - name: Плохо
      cards:
        - name: Без ссылки
          url: ftp://x
          color: red
probes:
  - name: p
    type: http
    target: https://x.lan
    notify: [nobody]
`
	doc, err := Decode(strings.NewReader(bad))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Import(ctx, st, doc, ModeMerge)
	var ve config.ValidationError
	if err == nil || !errors.As(err, &ve) || len(ve) != 3 {
		t.Fatalf("ожидались три ошибки проверки, получено %v", err)
	}
	if after := exportYAML(t, st); after != before {
		t.Error("неудачный импорт изменил настройки")
	}
}

// The channel token does not get into the export, and a hidden URL is taken from the database on import.
func TestChannelTokenMasked(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	const secret = "telegram://123456:SECRET-TOKEN@telegram?chats=42"
	src := `version: 1
dashboard: {}
notifications:
  channels:
    - name: tg
      type: telegram
      url: "` + secret + `"
`
	doc, err := Decode(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Import(ctx, st, doc, ModeMerge); err != nil {
		t.Fatal(err)
	}
	out := exportYAML(t, st)
	if strings.Contains(out, "SECRET") || strings.Contains(out, "123456") {
		t.Fatalf("токен в экспорте:\n%s", out)
	}
	doc2, err := Decode(strings.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Import(ctx, st, doc2, ModeReplace); err != nil {
		t.Fatal(err)
	}
	snap, _ := st.LoadSnapshot(ctx)
	if snap.Channels[0].URL != secret {
		t.Errorf("URL канала потерян при повторном импорте")
	}
	// A hidden URL is not imported into a clean database, and the error does not contain the token.
	_, err = Import(ctx, openStore(t), doc2, ModeMerge)
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("ожидалась ошибка без токена, получено %v", err)
	}
}

func TestDecodeErrors(t *testing.T) {
	tests := []struct {
		name, src, want string
	}{
		{"пусто", "", "file is empty"},
		{"версия", "version: 2\n", "file version 2"},
		{"опечатка", "version: 1\ndashbord: {}\n", "dashbord"},
		{"длительность", "version: 1\nprobes:\n  - {name: a, type: http, target: 'https://a', interval: 5 minutes}\n", "duration"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Decode(strings.NewReader(tt.src))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("ошибка %v, ожидалось %q", err, tt.want)
			}
		})
	}
}

func TestFormatDuration(t *testing.T) {
	tests := []struct {
		d    time.Duration
		want string
	}{
		{0, "0s"},
		{time.Hour, "1h"},
		{60 * time.Second, "60s"},
		{90 * time.Minute, "5400s"},
		{1500 * time.Millisecond, "1500ms"},
	}
	for _, tt := range tests {
		if got := FormatDuration(tt.d); got != tt.want {
			t.Errorf("FormatDuration(%v) = %q, want %q", tt.d, got, tt.want)
		}
	}
}
