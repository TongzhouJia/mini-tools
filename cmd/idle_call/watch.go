package main

import (
	"fmt"
	"time"
)

// Mode 是眼下叫不叫。
type Mode string

const (
	ModeOn    Mode = "on"    // 数着：停手够久就叫
	ModeRest  Mode = "rest"  // 歇到 Until，到点叫
	ModePause Mode = "pause" // 临时关：这一趟不叫，离开过、再回来碰了键盘才重新数
	ModeOff   Mode = "off"   // 今天不叫了，到 Until（第二天凌晨四点）
)

// Rules 是他定的几个数。
type Rules struct {
	After  time.Duration // 停手多久叫第一声
	Every  time.Duration // 没反应，隔多久再叫
	GiveUp time.Duration // 连着叫了这么久还没人理，这一趟就不叫了（睡了、出门了）
}

// Watch 只管规矩，不碰真东西：几点了、手停了多久都由外面告诉它，测试时好拨钟。
type Watch struct {
	Rules
	Mode  Mode
	Until time.Time // 歇到几点、今天关到几点
	Rest  int       // 这回歇几分钟
	Why   string    // 临时关是因为什么；空＝他自己点的

	last   time.Time // 上回碰键盘鼠标
	from   time.Time // 从几点起数停手：一般就是 last，从手机上重新打开的话是打开那一刻
	armed  bool      // 碰过键盘才开始数，不然凌晨四点一到就叫起来了
	calls  int       // 这一趟叫了几声
	first  time.Time // 这一趟头一声是几点
	next   time.Time // 下一声最早几点
	rested bool      // 这一串是歇够了叫的，不是停手叫的
}

// Call 是要发到手机上的一声。
type Call struct {
	N                 int
	Title, Body, Icon string
}

// Step 每隔几秒走一次。idle＝键盘鼠标停了多久；hold＝休息灯那边正在喊，别两头一起喊。
// call 不为空就往手机上发一声；back＝叫着的时候他回来了，手机上那条该收掉。
func (w *Watch) Step(now time.Time, idle time.Duration, hold bool) (call *Call, back bool) {
	last := now.Add(-idle)
	if w.last.IsZero() { // 刚起来：不知道他在不在，等他碰一下再说
		w.last, w.from = last, last
	}
	away := last.Sub(w.last) // 这回碰键盘之前离开了多久
	touched := away > time.Second
	if touched {
		w.last = last
	}

	switch w.Mode {
	case ModeOff:
		if now.Before(w.Until) {
			return nil, false
		}
		w.reset(ModeOn)
		w.armed, touched = false, touched && !last.Before(w.Until)
	case ModePause:
		if !touched || away < w.After {
			return nil, false
		}
		w.reset(ModeOn)
	case ModeRest:
		if now.Before(w.Until) {
			return nil, false
		}
		late := now.Sub(w.Until) > w.After // 电脑中间关着，早过点了，别补叫
		w.reset(ModeOn)
		w.armed, w.from = !late, last
		if late || idle < time.Minute { // 已经坐回来了，不用叫
			return nil, false
		}
		w.rested = true
		return w.ring(now), false
	}

	if touched {
		back = w.calls > 0
		w.armed, w.calls, w.rested, w.from = true, 0, false, last
	}
	if !w.armed || hold {
		return nil, back
	}
	switch {
	case w.calls == 0 && now.Sub(w.from) >= w.After:
		return w.ring(now), back
	case w.calls > 0 && !now.Before(w.next):
		if now.Sub(w.first) > w.GiveUp {
			w.armed = false
			return nil, back
		}
		return w.ring(now), back
	}
	return nil, back
}

func (w *Watch) ring(now time.Time) *Call {
	w.calls++
	if w.calls == 1 {
		w.first = now
	}
	w.next = now.Add(w.Every)
	c := &Call{N: w.calls}
	if w.rested {
		c.Title = fmt.Sprintf("歇够%s啦", spell(time.Duration(w.Rest)*time.Minute))
		if w.calls > 1 {
			c.Title = fmt.Sprintf("歇完又过了%s", spell(now.Sub(w.first)))
		}
	} else {
		c.Title = fmt.Sprintf("键盘%s没动了", spell(now.Sub(w.from)))
	}
	switch {
	case w.calls == 1 && w.rested:
		c.Icon, c.Body = "clawd_wave", "时间到，回来吧 🥰 还想歇就点我再设一个"
	case w.calls == 1:
		c.Icon, c.Body = "clawd_wait", "接着弄，还是歇会儿？点我设一个 🥺"
	case w.calls == 2:
		c.Icon, c.Body = "clawd_wave", "我又来啦，回一下嘛 😗"
	case w.calls%2 == 1:
		c.Icon, c.Body = "clawd_sad", "还不理我 😢"
	default:
		c.Icon, c.Body = "clawd_rain", "淋着雨等你呢 😭"
	}
	return c
}

// Missed：这一声没送到手机上，一分钟后再试，不等五分钟。
func (w *Watch) Missed(now time.Time) {
	if w.calls > 0 {
		w.next = now.Add(time.Minute)
	}
}

// reset 换个状态，正在叫的那一串作废。
func (w *Watch) reset(m Mode) {
	w.Mode, w.Until, w.Why = m, time.Time{}, ""
	w.calls, w.rested = 0, false
}

// StartRest 歇 min 分钟，到点叫。
func (w *Watch) StartRest(now time.Time, min int) {
	w.reset(ModeRest)
	w.Rest, w.Until = min, now.Add(time.Duration(min)*time.Minute)
}

// Pause 临时关：这一趟不叫。
func (w *Watch) Pause(why string) {
	w.reset(ModePause)
	w.Why = why
}

// OffToday 今天不叫了，明天他头一回碰键盘再接着数。
func (w *Watch) OffToday(now time.Time) {
	w.reset(ModeOff)
	w.Until = nextDay(now)
}

// Resume 从手机上重新打开：从这会儿起数。
func (w *Watch) Resume(now time.Time) {
	w.reset(ModeOn)
	w.armed, w.from = true, now
}

// Lamp 他在手机上点了「关灯」，当他睡了。正歇着的照样到点叫。
func (w *Watch) Lamp() bool {
	if w.Mode != ModeOn {
		return false
	}
	w.Pause("灯关了，当你睡了")
	return true
}

// nextDay：凌晨四点算换了一天，跟背单词、督学那边一致。
func nextDay(now time.Time) time.Time {
	t := time.Date(now.Year(), now.Month(), now.Day(), 4, 0, 0, 0, now.Location())
	if !now.Before(t) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

func spell(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	switch {
	case m < 60:
		return fmt.Sprintf(" %d 分钟", m)
	case m%60 == 0:
		return fmt.Sprintf(" %d 小时", m/60)
	}
	return fmt.Sprintf(" %d 小时 %d 分钟", m/60, m%60)
}
