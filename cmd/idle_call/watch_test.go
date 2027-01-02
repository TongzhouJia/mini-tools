package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// 假时钟：十秒走一步，跟真的一样。typing＝这会儿手在键盘上。
type sim struct {
	t      *testing.T
	w      *Watch
	now    time.Time
	touch  time.Time
	hold   bool
	log    []string
	titles []string
}

func newSim(t *testing.T, at string) *sim {
	s := &sim{t: t, now: clock(1, at)}
	s.touch = s.now.Add(-3 * time.Hour) // 起来的时候他不在
	s.w = &Watch{Rules: Rules{10 * time.Minute, 5 * time.Minute, time.Hour}, Mode: ModeOn}
	s.step()
	return s
}

func clock(day int, at string) time.Time {
	t, err := time.ParseInLocation("15:04", at, time.Local)
	if err != nil {
		panic(err)
	}
	return time.Date(2027, 1, day, t.Hour(), t.Minute(), 0, 0, time.Local)
}

func (s *sim) step() {
	c, back := s.w.Step(s.now, s.now.Sub(s.touch), s.hold)
	if c != nil {
		s.log = append(s.log, s.now.Format("15:04"))
		s.titles = append(s.titles, c.Title)
	}
	if back {
		s.log = append(s.log, "回来")
	}
}

func (s *sim) until(day int, at string, typing bool) {
	for end := clock(day, at); s.now.Before(end); {
		s.now = s.now.Add(10 * time.Second)
		if typing {
			s.touch = s.now.Add(-time.Second)
		}
		s.step()
	}
}

func (s *sim) type_(at string) { s.until(s.now.Day(), at, true) }
func (s *sim) away(at string)  { s.until(s.now.Day(), at, false) }

func (s *sim) want(what string, log ...string) {
	s.t.Helper()
	if got, w := fmt.Sprint(s.log), fmt.Sprint(log); got != w {
		s.t.Errorf("%s：\n  得到 %s\n  应该 %s", what, got, w)
	}
	s.log = nil
}

func TestCallsEveryFiveMinutesUntilHeIsBack(t *testing.T) {
	s := newSim(t, "09:00")
	s.away("09:50")
	s.want("起来以后他还没碰过键盘，不叫")
	s.type_("10:00")
	s.away("10:27")
	s.want("停手十分钟叫一声，没反应每五分钟再叫", "10:10", "10:15", "10:20", "10:25")
	if s.titles[0] != "键盘 10 分钟没动了" || s.titles[3] != "键盘 25 分钟没动了" {
		t.Errorf("标题不对：%q", s.titles)
	}
	s.type_("10:40")
	s.want("碰了键盘就不叫了，手机上那条收掉", "回来")
	s.away("10:52")
	s.want("再停手，从头数", "10:50")
}

func TestShortPausesAreFine(t *testing.T) {
	s := newSim(t, "09:00")
	s.type_("09:10")
	for _, at := range []string{"09:19", "09:29", "09:39"} { // 每回停九分钟，再敲一分钟
		s.away(at)
		s.type_(s.now.Add(time.Minute).Format("15:04"))
	}
	s.want("停不到十分钟不叫")
}

func TestGivesUpAfterAnHour(t *testing.T) {
	s := newSim(t, "09:00")
	s.type_("10:00")
	s.until(2, "03:00", false)
	if len(s.log) != 13 || s.log[0] != "10:10" || s.log[12] != "11:10" {
		t.Errorf("连叫一个钟头没人理就停，得到 %v", s.log)
	}
	s.log = nil
	s.until(2, "03:05", true)
	s.until(2, "03:16", false)
	s.want("人回来过，下一趟照叫", "回来", "03:15")
}

func TestRest(t *testing.T) {
	s := newSim(t, "09:00")
	s.type_("10:00")
	s.away("10:12")
	s.w.StartRest(s.now, 30)
	s.away("10:53")
	s.want("歇半小时：中间不叫，到点叫，没反应接着叫", "10:10", "10:42", "10:47", "10:52")
	if s.titles[1] != "歇够 30 分钟啦" || s.titles[2] != "歇完又过了 5 分钟" {
		t.Errorf("标题不对：%q", s.titles)
	}
	s.type_("11:00")
	s.w.StartRest(s.now, 5)
	s.away("11:06")
	s.want("歇得比十分钟短，也是到点就叫", "回来", "11:05")
	s.type_("11:10")
	s.w.StartRest(s.now, 20)
	s.away("11:25")
	s.type_("11:35")
	s.away("11:46")
	s.want("没到点就回来了，到点不叫；再停手照数", "回来", "11:45")
}

func TestRestAgainFromTheCall(t *testing.T) {
	s := newSim(t, "09:00")
	s.type_("10:00")
	s.w.StartRest(s.now, 20)
	s.away("10:22")
	s.w.StartRest(s.now, 60)
	s.away("11:23")
	s.want("到点了接着歇", "10:20", "11:22")
	if s.titles[1] != "歇够 1 小时啦" {
		t.Errorf("标题不对：%q", s.titles)
	}
}

func TestPauseIsForOneTripOnly(t *testing.T) {
	s := newSim(t, "09:00")
	s.type_("10:00")
	s.away("10:11")
	s.w.Pause("")
	s.away("11:30")
	s.want("临时关：这一趟不叫", "10:10")
	s.type_("11:40")
	s.away("11:51")
	s.want("回来过，下一趟照叫", "11:50")

	// 人还坐着就先点了临时关，接着又敲了几下才走
	s.type_("12:00")
	s.w.Pause("")
	s.type_("12:06")
	s.away("12:40")
	s.want("先点再走，这一趟也不叫", "回来")
	s.type_("12:45")
	s.away("12:56")
	s.want("下一趟照叫", "12:55")
}

func TestOffToday(t *testing.T) {
	s := newSim(t, "20:00")
	s.type_("21:00")
	s.away("21:12")
	s.w.OffToday(s.now)
	s.type_("21:30")
	s.until(2, "06:40", false)
	s.want("今天关了：晚上不叫，凌晨四点也不叫", "21:10")
	s.type_("07:24")
	s.away("07:35")
	s.want("第二天碰过键盘，照叫", "07:34")
}

func TestOffTodayAfterMidnight(t *testing.T) {
	s := newSim(t, "01:00")
	s.w.OffToday(s.now)
	if want := clock(1, "04:00"); !s.w.Until.Equal(want) {
		t.Errorf("半夜一点关，关到当天四点，得到 %v", s.w.Until)
	}
	s.type_("04:30") // 熬着夜，过了四点还在敲
	s.away("04:41")
	s.want("过了四点就是新的一天", "04:40")
}

func TestLampMeansAsleep(t *testing.T) {
	s := newSim(t, "12:00")
	s.type_("13:09")
	if !s.w.Lamp() {
		t.Error("数着的时候关灯，该当他睡了")
	}
	s.away("14:35")
	s.want("关灯睡觉，不叫")
	s.type_("14:36")
	s.away("14:47")
	s.want("起来碰过键盘，照叫", "14:46")

	s.w.StartRest(s.now, 40)
	if s.w.Lamp() {
		t.Error("设了歇多久，关灯不该把它冲掉")
	}
	s.away("15:28")
	s.want("设了歇多久又关灯的，到点照叫", "15:27")
}

func TestResumeFromThePhone(t *testing.T) {
	s := newSim(t, "09:00")
	s.type_("10:00")
	s.w.OffToday(s.now)
	s.away("11:00")
	s.w.Resume(s.now)
	s.away("11:11")
	s.want("人不在电脑前，手机上重新打开：从打开那会儿数十分钟", "11:10")
}

func TestHoldWhileTheRestLampIsCalling(t *testing.T) {
	s := newSim(t, "09:00")
	s.type_("10:00")
	s.hold = true
	s.away("10:31")
	s.want("休息灯那边在喊，这边不出声")
	s.hold = false
	s.away("10:33")
	if len(s.log) != 1 {
		t.Errorf("它喊完了接着叫，得到 %v", s.log)
	}
}

func TestMissedCallIsRetried(t *testing.T) {
	s := newSim(t, "09:00")
	s.type_("10:00")
	s.away("10:10")
	s.want("头一声", "10:10")
	s.w.Missed(s.now)
	s.away("10:12")
	s.want("没送到，一分钟后再试", "10:11")
}

func TestComputerWasOffWhenTheRestEnded(t *testing.T) {
	s := newSim(t, "18:00")
	s.w.StartRest(clock(1, "10:00"), 30)
	s.away("18:30")
	s.want("早过点了，不补叫")
}

func TestTitlesReadWell(t *testing.T) {
	for d, want := range map[time.Duration]string{
		10 * time.Minute: " 10 分钟", 60 * time.Minute: " 1 小时", 65 * time.Minute: " 1 小时 5 分钟",
	} {
		if got := spell(d); got != want {
			t.Errorf("spell(%v) = %q，应该 %q", d, got, want)
		}
	}
	w := &Watch{Rules: Rules{Every: time.Minute}, calls: 0}
	for i := 0; i < 8; i++ {
		c := w.ring(time.Now())
		if c.Title == "" || c.Body == "" || !strings.HasPrefix(c.Icon, "clawd_") {
			t.Errorf("第 %d 声缺东西：%+v", i+1, c)
		}
	}
}
