package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// 分堆（2027-01-02）：还没学的词里，单个的动词、纯平假名的先不出卡，留到句子里学；片假名、复合词各拎成一堆，单独背。
// 词表一个字不动，只多一份 _分堆.csv 记着哪个词归哪堆；挪回去就是删掉它那一行。

const pilesName = "_分堆.csv"

const pilesHelp = `分堆（只有日语那份有）：
  词表目录里有 _分堆.csv（表头 序号、堆、组、次、日文，按序号认，日文只给人看）就照它分，没有就跟从前一样一课一课出：
  · 堆写「放句子里」的：不出卡。单个的动词、纯平假名的词在这儿，留到那一课的句子里学。
  · 堆写「片假名」「复合词」的：下一课里不出，首页各有一块，点了单独背，一组二十来个。
    跟学新课一样先过第一遍、再考两轮，明天起跟别的词一块复习；一组完了按回车接着下一组。
    过到一半、考到一半退出去，再点进来接着来。这两堆不算在「一天 3 课」里。
  · 没写进去的照旧跟着课走。已经学过的词不看这份，该复习照样复习。
  自己攒的词（生词插队.csv）想归堆也往里写；没写的照旧排在新词最前面，动词也一样出卡。
  想把哪个词挪回课里，删掉它那一行就行，不用重启。
`

// pileOrder：首页上那几块的先后。不在这里头的堆名（放句子里）都不出卡。
var pileOrder = []string{"片假名", "复合词"}

func isPile(name string) bool {
	for _, p := range pileOrder {
		if p == name {
			return true
		}
	}
	return false
}

type pileAt struct {
	pile       string
	group, seq int
}

// loadPiles：序号 → 归哪堆、第几组、组里第几个。没有这份文件就是不分堆。
func loadPiles(dir string) (map[string]pileAt, error) {
	b, err := os.ReadFile(filepath.Join(dir, pilesName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(b), "\ufeff")))
	r.FieldsPerRecord = -1
	recs, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(recs) == 0 {
		return nil, nil
	}
	out := map[string]pileAt{}
	for i, rec := range recs[1:] {
		id, p := at(recs[0], rec, "序号"), pileAt{pile: at(recs[0], rec, "堆")}
		if id == "" || p.pile == "" {
			continue
		}
		if isPile(p.pile) {
			var e1, e2 error
			p.group, e1 = strconv.Atoi(at(recs[0], rec, "组"))
			p.seq, e2 = strconv.Atoi(at(recs[0], rec, "次"))
			if e1 != nil || e2 != nil || p.group < 1 {
				return nil, fmt.Errorf("第 %d 行（序号 %s）的组、次要写数字", i+2, id)
			}
		}
		out[id] = p
	}
	return out, nil
}

// applyPiles：给词标上归哪堆。文件读不懂就当没分堆，别因为它背不了词。
func applyPiles(dir string, words []word) {
	piles, err := loadPiles(dir)
	if err != nil {
		log.Printf("%s 读不懂，这回不分堆：%v", pilesName, err)
		return
	}
	for i := range words {
		if p, ok := piles[words[i].ID]; ok {
			words[i].Pile, words[i].Group, words[i].seq = p.pile, p.group, p.seq
		}
	}
}

type pileOut struct {
	Name  string `json:"name"`
	Total int    `json:"total"` // 这一堆一共几个
	Left  int    `json:"left"`  // 还没过的
	Group int    `json:"group"` // 接下来是第几组，0＝全过完了
	N     int    `json:"n"`     // 这一组还有几个没过
	Exam  int    `json:"exam"`  // 这一组今天标了要学、两轮还没考完的
}

// pileWords：这一堆的词，按组、按组里的先后。
func pileWords(words []word, name string) []word {
	var out []word
	for _, w := range words {
		if w.Pile == name {
			out = append(out, w)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[i].Group < out[j].Group
		}
		return out[i].seq < out[j].seq
	})
	return out
}

// pileNext：接下来该背哪一组——头一个还有没过的、或者今天标了要学却没考完两轮的组。要拿着 s.mu。
func (s *server) pileNext(list []word) (group int, fresh, pool []word) {
	t := today()
	rounds := s.roundsToday(t)
	for i := 0; i < len(list); {
		j := i
		fresh, pool = []word{}, nil
		for ; j < len(list) && list[j].Group == list[i].Group; j++ {
			st := s.state[list[j].ID]
			switch {
			case st == nil:
				fresh = append(fresh, list[j])
			case st.Status == stLearning && st.First == t && st.Reviews == 0 && rounds[list[j].ID] < 2:
				pool = append(pool, list[j])
			}
		}
		if len(fresh)+len(pool) > 0 {
			return list[i].Group, fresh, pool
		}
		i = j
	}
	return 0, []word{}, nil
}

// roundsToday：今天每个词当天那两轮考过几轮，从记录里数。
func (s *server) roundsToday(day string) map[string]int {
	n := map[string]int{}
	b, err := os.ReadFile(filepath.Join(s.data, "记录", day+".csv"))
	if err != nil {
		return n
	}
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(b), "\ufeff")))
	r.FieldsPerRecord = -1
	recs, _ := r.ReadAll() // 读坏了就当没考过，顶多再考一回
	for _, rec := range recs {
		if len(rec) < 7 {
			continue
		}
		switch rec[5] {
		case stepNames["round1"]:
			n[rec[1]] = max(n[rec[1]], 1)
		case stepNames["round2"]:
			n[rec[1]] = 2
		}
	}
	return n
}

// homePiles：首页那几块。这一堆一个词都没有就不摆。要拿着 s.mu。
func (s *server) homePiles(words []word) []pileOut {
	var out []pileOut
	for _, name := range pileOrder {
		list := pileWords(words, name)
		if len(list) == 0 {
			continue
		}
		p := pileOut{Name: name, Total: len(list)}
		for _, w := range list {
			if s.state[w.ID] == nil {
				p.Left++
			}
		}
		g, fresh, pool := s.pileNext(list)
		p.Group, p.N, p.Exam = g, len(fresh), len(pool)
		out = append(out, p)
	}
	return out
}

// GET /api/lesson?pile=片假名：这一堆接下来那一组，样子跟一课一样。
func (s *server) pileLesson(w http.ResponseWriter, name string) {
	if !isPile(name) {
		fail(w, http.StatusNotFound, "没有「"+name+"」这一堆")
		return
	}
	words, _ := s.words()
	list := pileWords(words, name)
	s.mu.Lock()
	defer s.mu.Unlock()
	g, fresh, pool := s.pileNext(list)
	writeJSON(w, map[string]any{"pile": name, "part": g, "size": len(fresh) + len(pool), "words": fresh, "pool": pool})
}
