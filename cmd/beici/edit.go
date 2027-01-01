package main

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// 网页上直接改卡片（2027-01-01）：背到哪张觉得写得不对，当场改，写回词表里的那一行，别的行一个字节不动。

const editHelp = `改卡片（日语、英语两份都有）：
  背的时候翻开答案，按 E 或者点底下的「改这张」，中文、日文、假名直接改；回车存，Esc 不改了。
  写回词表里那一行（按份拆分 的 NNN.csv、生词插队.csv），别的行一个字节不动；在哪一格、哪天考不变，
  这一轮后面还排着的同一张跟着换。日文后头改的是假名，「假名」那栏自己跟着改（低下 → 低下します，ていか → ていかします）。
  每改一张往 -data 下的 改过的卡片.csv 记一行：改前什么样、改后什么样，改错了照着它改回来。
`

// tableMu：改词表的都是「读整个文件、改、写回去」，夜里攒词往 生词插队.csv 加行跟这儿改卡片别撞上。
var tableMu sync.Mutex

// POST /api/edit {id, zh, ja, kana}：改一张，回改完以后从文件里重新读出来的那张。
func (s *server) handleEdit(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID   string `json:"id"`
		Zh   string `json:"zh"`
		Ja   string `json:"ja"`   // 英语那份是英文
		Kana string `json:"kana"` // 英语那份是变化
	}
	if err := readBody(r, &in); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	oneLine := func(t string) string { return strings.Join(strings.Fields(t), " ") }
	zh, ja, kana := oneLine(in.Zh), oneLine(in.Ja), oneLine(in.Kana)
	ansCol, sideCol := "日文", "假名"
	if *lang == "en" {
		ansCol, sideCol = "英文", "变化"
	}
	if !usableZh(zh) || ja == "" {
		fail(w, http.StatusBadRequest, "中文、"+ansCol+"都得有字")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.find(in.ID)
	if !ok {
		fail(w, http.StatusNotFound, "词表里没有序号 "+in.ID)
		return
	}
	set := map[string]string{}
	if zh != old.Zh {
		set["中文"] = zh
	}
	// 日文、假名动了一个就两个一块写：表里是辞书形、卡片上换成ます形的那些，只写一个对不上。没动就别碰表里原来的。
	if ja != old.Ja || kana != old.Kana {
		if *lang != "en" && kana == "" {
			if hasHan(ja) {
				fail(w, http.StatusBadRequest, "假名空着，念的时候会念错，补上")
				return
			}
			kana = ja
		}
		if m, ok := masuForms[in.ID]; ok && m.orig == ja {
			fail(w, http.StatusBadRequest, "「"+ja+"」是辞书形，这份一律显示ます形，写了也还是显示「"+m.ja+"」")
			return
		}
		set[ansCol], set[sideCol] = ja, kana
	}
	if len(set) == 0 {
		writeJSON(w, old)
		return
	}
	if err := editRow(s.dir, in.ID, set); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	now, ok := s.find(in.ID) // 从文件里重新读：页面上看见的就是存下的
	if !ok {
		fail(w, http.StatusInternalServerError, "写进去了，可再读就找不着这张了")
		return
	}
	s.logEdit(old, now)
	writeJSON(w, now)
}

func (s *server) logEdit(old, now word) {
	err := appendRows(filepath.Join(s.data, "改过的卡片.csv"),
		[]string{"时间", "序号", "课", "改前中文", "改前日文", "改前假名", "改后中文", "改后日文", "改后假名"},
		[]map[string]string{{"时间": time.Now().Format("2006-01-02 15:04:05"), "序号": now.ID, "课": fmt.Sprint(now.Part),
			"改前中文": old.Zh, "改前日文": old.Ja, "改前假名": old.Kana, "改后中文": now.Zh, "改后日文": now.Ja, "改后假名": now.Kana}})
	if err != nil { // 词表已经改好了，留底没留成不算没改
		log.Printf("改过的卡片.csv 没记上：%v", err)
	}
}

// editRow：在词表目录里找到这个序号的那一行，只换 set 里那几栏，别的行、BOM、换行符都不动。
func editRow(dir, id string, set map[string]string) error {
	tableMu.Lock()
	defer tableMu.Unlock()
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if e.IsDir() || !isTable(e.Name()) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		lines := strings.SplitAfter(string(b), "\n")
		head := csvLine(lines[0])
		for i := 1; i < len(lines); i++ {
			rec := csvLine(lines[i])
			if at(head, rec, "序号") != id {
				continue
			}
			for len(rec) < len(head) {
				rec = append(rec, "")
			}
			n := 0
			for j, h := range head {
				if v, ok := set[h]; ok {
					rec[j] = v
					n++
				}
			}
			if n != len(set) {
				return fmt.Errorf("%s 的表头对不上，没改", e.Name())
			}
			line, err := joinCSV(rec)
			if err != nil {
				return err
			}
			lines[i] = line + lines[i][len(strings.TrimRight(lines[i], "\r\n")):]
			return writeFile(path, []byte(strings.Join(lines, "")))
		}
	}
	return errors.New("词表里没有序号 " + id)
}

// at：这一行里「name」那一栏。
func at(head, rec []string, name string) string {
	for i, h := range head {
		if h == name && i < len(rec) {
			return rec[i]
		}
	}
	return ""
}

func joinCSV(rec []string) (string, error) {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	if err := w.Write(rec); err != nil {
		return "", err
	}
	w.Flush()
	return strings.TrimSuffix(b.String(), "\n"), w.Error()
}
