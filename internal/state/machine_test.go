package state

import (
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/probe"
)

var t0 = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

// Буквы последовательности проверок: o — быстрый успех, s — медленный успех, f — неудача.
func results(seq string) []probe.Result {
	out := make([]probe.Result, len(seq))
	for i, c := range seq {
		r := probe.Result{ProbeID: 1, At: t0.Add(time.Duration(i+1) * time.Minute), Latency: 40 * time.Millisecond}
		switch c {
		case 'o':
			r.OK = true
		case 's':
			r.OK, r.Degraded, r.Latency = true, true, 2*time.Second
		case 'f':
			r.Err = "таймаут"
		}
		out[i] = r
	}
	return out
}

// TestStepTable проходит каждую строку таблицы «Состояния пробы» из spec.md
// и границы порогов: на одну проверку меньше порога переход не происходит.
func TestStepTable(t *testing.T) {
	th := Thresholds{Fail: 3, OK: 2}
	tests := []struct {
		row   string // строка таблицы
		from  Status
		seq   string
		want  Status
		trans []Status // ожидаемые переходы по порядку: куда
	}{
		// UNKNOWN → UP: первая успешная проверка.
		{"UNKNOWN→UP", Unknown, "o", Up, []Status{Up}},
		{"UNKNOWN→UP медленным ответом", Unknown, "s", Up, []Status{Up}},
		{"UNKNOWN→UP после неудач ниже порога", Unknown, "ffo", Up, []Status{Up}},

		// UNKNOWN, UP, DEGRADED → DOWN: fail_threshold неудач подряд.
		{"UNKNOWN→DOWN", Unknown, "fff", Down, []Status{Down}},
		{"UNKNOWN: неудач меньше порога", Unknown, "ff", Unknown, nil},
		{"UP→DOWN", Up, "fff", Down, []Status{Down}},
		{"UP: неудач меньше порога", Up, "ff", Up, nil},
		{"UP: серия неудач прервана успехом", Up, "ffoff", Up, nil},
		{"DEGRADED→DOWN", Degraded, "fff", Down, []Status{Down}},
		{"DEGRADED: неудач меньше порога", Degraded, "ff", Degraded, nil},

		// UP → DEGRADED: fail_threshold медленных ответов подряд.
		{"UP→DEGRADED", Up, "sss", Degraded, []Status{Degraded}},
		{"UP: медленных меньше порога", Up, "ss", Up, nil},
		{"UP: серия медленных прервана быстрым", Up, "ssoss", Up, nil},
		{"UP: серия медленных прервана неудачей", Up, "ssfss", Up, nil},
		{"UNKNOWN: первый медленный ответ входит в серию", Unknown, "sss", Degraded, []Status{Up, Degraded}},

		// DEGRADED → UP: ok_threshold быстрых ответов подряд.
		{"DEGRADED→UP", Degraded, "oo", Up, []Status{Up}},
		{"DEGRADED: быстрых меньше порога", Degraded, "o", Degraded, nil},
		{"DEGRADED: медленный сбрасывает серию быстрых", Degraded, "osos", Degraded, nil},

		// DOWN → UP или DEGRADED: ok_threshold успехов подряд.
		{"DOWN→UP", Down, "oo", Up, []Status{Up}},
		{"DOWN→DEGRADED, последний ответ медленный", Down, "os", Degraded, []Status{Degraded}},
		{"DOWN→UP, медленные тоже успех", Down, "so", Up, []Status{Up}},
		{"DOWN: успехов меньше порога", Down, "o", Down, nil},
		{"DOWN: серия успехов прервана неудачей", Down, "ofo", Down, nil},

		// Полный цикл: упал и поднялся.
		{"UP→DOWN→UP", Up, "fffoo", Up, []Status{Down, Up}},
	}
	for _, tt := range tests {
		t.Run(tt.row, func(t *testing.T) {
			s := Snapshot{ProbeID: 1, Status: tt.from, Since: t0}
			var got []Status
			for _, r := range results(tt.seq) {
				var tr *Transition
				s, tr = Step(s, th, r)
				if tr != nil {
					if tr.At != r.At || s.Since != r.At || tr.ProbeID != 1 {
						t.Errorf("переход %v: время %v, since %v, ожидалось %v", tr.To, tr.At, s.Since, r.At)
					}
					got = append(got, tr.To)
				}
			}
			if s.Status != tt.want {
				t.Errorf("состояние %s, ожидалось %s", s.Status, tt.want)
			}
			if len(got) != len(tt.trans) {
				t.Fatalf("переходы %v, ожидалось %v", got, tt.trans)
			}
			for i := range got {
				if got[i] != tt.trans[i] {
					t.Fatalf("переходы %v, ожидалось %v", got, tt.trans)
				}
			}
		})
	}
}

// TestStepDefaultThresholds — пороги по умолчанию: 3 неудачи, 1 успех.
func TestStepDefaultThresholds(t *testing.T) {
	th := Thresholds{Fail: 3, OK: 1}
	tests := []struct {
		from Status
		seq  string
		want Status
	}{
		{Down, "o", Up},
		{Degraded, "o", Up},
		{Up, "ff", Up},
		{Up, "fff", Down},
	}
	for _, tt := range tests {
		s := Snapshot{ProbeID: 1, Status: tt.from}
		for _, r := range results(tt.seq) {
			s, _ = Step(s, th, r)
		}
		if s.Status != tt.want {
			t.Errorf("%s + %q = %s, ожидалось %s", tt.from, tt.seq, s.Status, tt.want)
		}
	}
	// Нулевые пороги из повреждённых настроек считаются единицей.
	s, tr := Step(Snapshot{Status: Up}, Thresholds{}, results("f")[0])
	if s.Status != Down || tr == nil {
		t.Errorf("нулевой порог: %s", s.Status)
	}
}

// TestPauseResume — строки «любое → PAUSED» и «PAUSED → UNKNOWN».
func TestPauseResume(t *testing.T) {
	at := t0.Add(time.Hour)
	for _, from := range []Status{Unknown, Up, Degraded, Down} {
		s := Snapshot{ProbeID: 1, Status: from, FailStreak: 2, OKStreak: 1, SlowStreak: 1}
		p, tr := Pause(s, at)
		if p.Status != Paused || tr == nil || tr.From != from || tr.To != Paused || p.Since != at {
			t.Errorf("пауза из %s: %+v %+v", from, p, tr)
		}
		if p.FailStreak != 0 || p.OKStreak != 0 || p.SlowStreak != 0 {
			t.Errorf("пауза из %s не сбросила серии: %+v", from, p)
		}
		// Результаты на паузе не меняют состояние.
		for _, r := range results("fffooo") {
			var tr2 *Transition
			if p, tr2 = Step(p, Thresholds{Fail: 1, OK: 1}, r); tr2 != nil {
				t.Errorf("переход на паузе: %+v", tr2)
			}
		}
		if _, tr := Pause(p, at); tr != nil {
			t.Error("повторная пауза дала переход")
		}
		r, tr := Resume(p, at.Add(time.Minute))
		if r.Status != Unknown || tr == nil || tr.From != Paused || tr.To != Unknown || r.LastLatency != nil {
			t.Errorf("снятие паузы: %+v %+v", r, tr)
		}
		if _, tr := Resume(r, at); tr != nil {
			t.Error("снятие паузы с активной пробы дало переход")
		}
	}
}

// TestStepLatencyAndCert — последний отклик хранится только для успешной проверки.
func TestStepLatencyAndCert(t *testing.T) {
	cert := t0.Add(30 * 24 * time.Hour)
	tests := []struct {
		name    string
		r       probe.Result
		wantLat *time.Duration
	}{
		{"успех", probe.Result{OK: true, Latency: 38 * time.Millisecond, CertUntil: &cert}, ptr(38 * time.Millisecond)},
		{"неудача", probe.Result{Latency: 5 * time.Second, Err: "таймаут"}, nil},
	}
	for _, tt := range tests {
		s, _ := Step(Snapshot{Status: Up}, Thresholds{Fail: 3, OK: 1}, tt.r)
		if (s.LastLatency == nil) != (tt.wantLat == nil) || (s.LastLatency != nil && *s.LastLatency != *tt.wantLat) {
			t.Errorf("%s: отклик %v", tt.name, s.LastLatency)
		}
	}
	s, _ := Step(Snapshot{Status: Up}, Thresholds{Fail: 3, OK: 1}, probe.Result{OK: true, CertUntil: &cert})
	s, _ = Step(s, Thresholds{Fail: 3, OK: 1}, probe.Result{Err: "таймаут"})
	if s.CertUntil == nil || !s.CertUntil.Equal(cert) {
		t.Errorf("срок сертификата потерян после неудачи: %v", s.CertUntil)
	}
}

func ptr[T any](v T) *T { return &v }
