# x11image.py —— 把一张图片文件放进电脑剪贴板（Ctrl+V 就出来），不要焦点、不弹窗。
#
# 跟 voice_clip 的 x11copy.py 一个路子：后台程序走 Wayland 写不了剪贴板（得有键盘焦点），
# 从 XWayland 那边当 CLIPBOARD 的主人就不用，mutter 会同步给整个桌面。
#
# 网页、聊天软件只认 image/png：本来就是 PNG 的原样给，别的（手机拍的 JPEG 之类）先转成 PNG，
# 顺带按照片里记的方向转正。转好了才接剪贴板，所以退出 0 的时候马上就能粘，不会贴出上一张。
#
# 用法：python3 -I x11image.py 图片文件
# 拿到剪贴板就退出 0，后台留一个进程守着内容（X11 的剪贴板谁复制谁持有），别人复制了新东西它自己退；
# 不成就退出 1，原因写在 stderr。
import glob
import os
import signal
import sys

path = sys.argv[1]

# 服务比桌面会话起得早，环境里多半没有这俩；XAUTHORITY 的文件名每次登录都换，挑最新的
os.environ.setdefault("DISPLAY", ":0")
if not os.path.exists(os.environ.get("XAUTHORITY", "")):
    run = os.environ.get("XDG_RUNTIME_DIR") or "/run/user/%d" % os.getuid()
    found = sorted(glob.glob(os.path.join(run, ".mutter-Xwaylandauth.*")), key=os.path.getmtime)
    if found:
        os.environ["XAUTHORITY"] = found[-1]
os.environ["GDK_BACKEND"] = "x11"

r, w = os.pipe()
if os.fork() > 0:
    os.close(w)
    msg = os.read(r, 4096).decode(errors="replace")
    if msg == "ok":
        sys.exit(0)
    sys.stderr.write(msg or "守剪贴板的进程没起来")
    sys.exit(1)

os.close(r)
os.setsid()  # 脱离调用方的进程组
signal.alarm(25)  # X 连不上、图坏了卡住时别一直挂着

try:
    import gi

    gi.require_version("Gtk", "3.0")
    gi.require_version("Gdk", "3.0")
    gi.require_version("GdkPixbuf", "2.0")
    from gi.repository import Gdk, GdkPixbuf, Gtk

    if Gdk.Display.get_default() is None:
        raise RuntimeError("连不上 XWayland（DISPLAY=%s）" % os.environ.get("DISPLAY"))

    with open(path, "rb") as f:
        png = f.read()
    if png[:8] != b"\x89PNG\r\n\x1a\n":
        try:
            pic = GdkPixbuf.Pixbuf.new_from_file(path)
        except Exception as e:  # GLib 的报错有时候是空的
            raise RuntimeError("这张图打不开（%s）" % (getattr(e, "message", "") or "格式不认识"))
        pic = pic.apply_embedded_orientation() or pic
        ok, png = pic.save_to_bufferv("png", ["compression"], ["1"])  # 压得轻一点：快好几倍，大不了多少
        if not ok:
            raise RuntimeError("转不成 PNG")
        png = bytes(png)
        del pic

    win = Gtk.Invisible()
    win.show()
    target = Gdk.Atom.intern("image/png", False)
    Gtk.selection_add_target(win, Gdk.SELECTION_CLIPBOARD, target, 0)
    win.connect("selection-get", lambda _w, sd, _info, _t: sd.set(target, 8, png))
    win.connect("selection-clear-event", lambda *_: Gtk.main_quit())
    if not Gtk.selection_owner_set(win, Gdk.SELECTION_CLIPBOARD, Gdk.CURRENT_TIME):
        raise RuntimeError("X11 没把 CLIPBOARD 给我")
    Gdk.Display.get_default().sync()
except BaseException as e:
    os.write(w, " ".join((str(e) or type(e).__name__).split()).encode()[:4000])  # 压成一行：那边只取最后一行
    os._exit(1)

os.write(w, b"ok")
os.close(w)
signal.alarm(0)
null = os.open(os.devnull, os.O_RDWR)
for fd in (0, 1, 2):
    os.dup2(null, fd)
Gtk.main()
