package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// 攒词写进词表的那一步：生词插队.csv 加一行、定在哪一课；撤掉就把那行拿走。

const insertName = "生词插队.csv"

var insertHead = map[string][]string{
	"ja": {"序号", "份", "日文", "假名", "中文", "来源", "类别"},
	"en": {"序号", "份", "英文", "变化", "中文", "来源"},
}

func (z *zanci) dir(lang string) string {
	if lang == "ja" {
		return z.jaDir
	}
	return z.enDir
}

// notebook：日语的 生词积累.csv，在 按份拆分 往上两层。
func (z *zanci) notebook() string {
	return filepath.Join(filepath.Dir(filepath.Dir(z.jaDir)), "生词积累.csv")
}

// enFile：英语那份进程的进度，每次现读，只看不写。
func (z *zanci) enFile() (f stateFile, err error) {
	b, err := os.ReadFile(z.enState)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &f)
	}
	if err != nil {
		return f, fmt.Errorf("英语的进度读不了：%v", err)
	}
	return f, nil
}

func (z *zanci) enWords() map[string]*wordState {
	f, _ := z.enFile()
	return f.Words
}

func (z *zanci) words(lang string) map[string]*wordState {
	if lang == "ja" {
		return z.jaState()
	}
	return z.enWords()
}

// place：核过的写进这门的 生词插队.csv。日语放进接下来要学的那一课，一课最多多塞 perLesson 个，满了放下一课；
// 英语不管第几份都先出（见 unseen），份只是照着填。已经在背的不进，标成没收。要拿着 z.mu。
func (z *zanci) place(lang string, items []*item) error {
	if len(items) == 0 {
		return nil
	}
	words, _, err := loadWords(z.dir(lang))
	if err != nil {
		return fmt.Errorf("词表读不了：%v", err)
	}
	st, from := map[string]*wordState(nil), 0
	if lang == "ja" {
		st = z.jaState()
	} else {
		f, err := z.enFile()
		if err != nil {
			return err
		}
		st, from = f.Words, f.From
	}
	next := nextPart(lang, words, st, from)
	extra := map[int]int{} // 每课里还没背的攒词有几个
	no := z.d.Cards[lang]
	for _, w := range words {
		no = max(no, insertNo(w.ID))
		if w.Caught && st[w.ID] == nil && w.Pile == "" {
			extra[w.Part]++
		}
	}
	for id := range st { // 词表里拿掉了、进度还在的号也不再用
		no = max(no, insertNo(id))
	}
	have := map[string]bool{} // 生词积累.csv 里已经有的
	if lang == "ja" {
		if have, err = notedWords(z.notebook()); err != nil {
			return err
		}
	}
	var rows, notes []map[string]string
	for _, it := range items {
		c := it.Cards[0]
		if why := inDeck(lang, words, st, next, c); why != "" {
			it.State, it.Why = stSkip, why
			continue
		}
		part := next
		for lang == "ja" && extra[part] >= perLesson {
			part++
		}
		extra[part]++
		no++
		it.Card, it.Part = fmt.Sprintf("s%03d", no), part
		row := map[string]string{"序号": it.Card, "份": strconv.Itoa(part), "中文": c.Zh, "来源": caughtSrc}
		if lang == "ja" {
			kana := c.Side
			if kana == "" {
				kana = c.Ja
			}
			row["日文"], row["假名"], row["类别"] = c.Ja, kana, "生词"
			if it.Noted = !have[c.Ja]; it.Noted {
				have[c.Ja] = true
				notes = append(notes, row)
			}
		} else {
			row["英文"], row["变化"] = c.Ja, c.Side
		}
		rows = append(rows, row)
		words = append(words, word{ID: it.Card, Part: part, Ja: c.Ja, Kana: c.Side, Caught: true}) // 同一拨里又来一个一样的也认得
	}
	if len(rows) == 0 {
		return nil
	}
	if err := appendRows(filepath.Join(z.dir(lang), insertName), insertHead[lang], rows); err != nil {
		return fmt.Errorf("写不进 %s：%v", insertName, err)
	}
	z.d.Cards[lang] = no
	if len(notes) > 0 {
		if err := appendRows(z.notebook(), []string{"日文", "假名", "中文"}, notes); err != nil { // 卡片已经进了，这份只是备着，写不成不算没进
			for _, it := range items {
				it.Noted = false
			}
			return nil
		}
	}
	return nil
}

// unplace：撤掉一张，从 生词插队.csv（和当时一起记的 生词积累.csv）里拿走那一行。要拿着 z.mu。
func (z *zanci) unplace(it *item) error {
	if err := dropRow(filepath.Join(z.dir(it.Lang), insertName), map[string]string{"序号": it.Card}); err != nil {
		return err
	}
	if it.Noted {
		c := it.Cards[0]
		return dropRow(z.notebook(), map[string]string{"日文": c.Ja, "中文": c.Zh})
	}
	return nil
}

// nextPart：接下来要学的是第几课。全过完了就是最后一课的下一课。
func nextPart(lang string, words []word, st map[string]*wordState, from int) int {
	last := 0
	if lang == "en" {
		words = unseen(words, st, from)
	}
	for _, w := range words {
		if st[w.ID] == nil && w.Pile == "" && !(lang == "en" && w.Caught) {
			return w.Part
		}
		last = max(last, w.Part)
	}
	return last + 1
}

// insertNo：s012 → 12，别的序号回 0。
func insertNo(id string) int {
	s, ok := strings.CutPrefix(id, "s")
	if !ok {
		return 0
	}
	n, _ := strconv.Atoi(s)
	return n
}

// inDeck：这个词是不是正在背、或者马上就轮到，是就说为什么不进。
// 完全会、毕业了的不拦：又来查，就是没记住，当新卡再进一次。后面课里还没学到的也不拦，到时候撞上了会就点完全会。
// 分出去的那几堆（放句子里的、单独背的）也不拦：那张卡这几天不会自己出来。
func inDeck(lang string, words []word, st map[string]*wordState, next int, c cand) string {
	mine := sameAs(lang, c.Ja, c.Side)
	if c.Alt != "" {
		mine = append(mine, sameAs(lang, c.Alt, c.Side)...)
	}
	for _, w := range words {
		hit := false
		for _, a := range sameAs(lang, w.Ja, w.Kana) {
			for _, b := range mine {
				hit = hit || a == b
			}
		}
		if !hit {
			continue
		}
		switch s := st[w.ID]; {
		case s != nil && s.Status == stLearning:
			return "已经在背"
		case s == nil && w.Pile == "" && (w.Caught || w.Part == next):
			return "已经排在前面了"
		}
	}
	return ""
}

// sameAs：认同一个词用的写法。「やはり/やっぱり」算两个；日语连读音一起比（開きます 有 あきます、ひらきます 两个词），変更 和 変更します 算一个。
func sameAs(lang, ja, kana string) []string {
	if lang == "en" {
		return strings.Split(strings.ToLower(ja), "/")
	}
	strip := func(s string) string {
		s = strings.Trim(s, "～〜 ")
		if t := strings.TrimSuffix(s, "します"); len([]rune(t)) > 1 {
			return t
		}
		return s
	}
	split := func(s string) []string { return strings.Split(strings.ReplaceAll(s, "／", "/"), "/") }
	js, ks := split(ja), split(kana)
	out := make([]string, len(js))
	for i, j := range js {
		k := j
		if len(ks) == len(js) && ks[i] != "" {
			k = ks[i]
		}
		out[i] = strip(j) + "|" + hira(strip(k))
	}
	return out
}

// ---------- 改 CSV：只动自己那几行，别的行一个字节都不变 ----------

func csvLine(line string) []string {
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(line, "\ufeff")))
	r.LazyQuotes = true
	rec, _ := r.Read()
	for i := range rec {
		rec[i] = strings.TrimSpace(rec[i])
	}
	return rec
}

// appendRows：照文件自己的表头在末尾加几行；没有这个文件就照 head 建一个。
func appendRows(path string, head []string, rows []map[string]string) error {
	tableMu.Lock()
	defer tableMu.Unlock()
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		b = []byte("\ufeff" + strings.Join(head, ",") + "\n")
	case err != nil:
		return err
	default:
		line, _, _ := strings.Cut(string(b), "\n")
		if head = csvLine(line); len(head) == 0 {
			return errors.New("表头读不懂")
		}
		if !bytes.HasSuffix(b, []byte("\n")) {
			b = append(b, '\n')
		}
	}
	buf := bytes.NewBuffer(b)
	w := csv.NewWriter(buf)
	for _, r := range rows {
		rec := make([]string, len(head))
		for i, h := range head {
			rec[i] = r[h]
		}
		w.Write(rec)
	}
	w.Flush()
	return writeFile(path, buf.Bytes())
}

// dropRow：从后往前找头一行每一栏都对得上 want 的，拿走。找不到（他自己删了）也算好。
func dropRow(path string, want map[string]string) error {
	tableMu.Lock()
	defer tableMu.Unlock()
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.SplitAfter(string(b), "\n")
	head := csvLine(lines[0])
	for i := len(lines) - 1; i > 0; i-- {
		rec := csvLine(lines[i])
		hit := 0
		for j, h := range head {
			if v, ok := want[h]; ok && j < len(rec) && rec[j] == v {
				hit++
			}
		}
		if hit == len(want) {
			return writeFile(path, []byte(strings.Join(append(lines[:i:i], lines[i+1:]...), "")))
		}
	}
	return nil
}

// notedWords：生词积累.csv 里已经有的日文。
func notedWords(path string) (map[string]bool, error) {
	out := map[string]bool{}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if rec := csvLine(line); len(rec) > 0 {
			out[rec[0]] = true
		}
	}
	return out, nil
}
