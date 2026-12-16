//go:build linux && (amd64 || arm64)

package grab

import (
	"encoding/binary"
	"testing"

	"golang.org/x/sys/unix"

	"chatterbox/internal/kms"
)

func TestReplyRoundTrip(t *testing.T) {
	want := kms.Exported{
		Width:       5120,
		Height:      1440,
		PixelFormat: 0x30334258,
		Pitch:       20480,
		Offset:      64,
		Modifier:    0x0300000000606014,
	}
	r := encodeReply(0, want)
	status, got := decodeReply(&r)
	if status != 0 {
		t.Errorf("status = %d,期望 0", status)
	}
	if got.Width != want.Width || got.Height != want.Height ||
		got.PixelFormat != want.PixelFormat || got.Pitch != want.Pitch ||
		got.Offset != want.Offset || got.Modifier != want.Modifier {
		t.Errorf("往返后不一致: got %+v, want %+v", got, want)
	}
}

func TestSendRecvWithFD(t *testing.T) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("socketpair: %v", err)
	}
	defer unix.Close(fds[0])
	defer unix.Close(fds[1])

	orig, err := unix.Open("/dev/null", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open /dev/null: %v", err)
	}
	defer unix.Close(orig)

	msg := encodeReply(0, kms.Exported{Width: 640, Height: 480, Modifier: 7})
	if err := sendMsg(fds[0], msg[:], orig); err != nil {
		t.Fatalf("sendMsg: %v", err)
	}
	var buf [replyLen]byte
	fd, err := recvMsg(fds[1], buf[:])
	if err != nil {
		t.Fatalf("recvMsg: %v", err)
	}
	if fd < 0 {
		t.Fatal("应答消息没有带上 fd")
	}
	defer unix.Close(fd)
	if buf != msg {
		t.Errorf("应答字节不一致")
	}
	var a, b unix.Stat_t
	if err := unix.Fstat(orig, &a); err != nil {
		t.Fatal(err)
	}
	if err := unix.Fstat(fd, &b); err != nil {
		t.Fatal(err)
	}
	if a.Ino != b.Ino {
		t.Errorf("收到的 fd inode=%d 与原 fd inode=%d 不同", b.Ino, a.Ino)
	}

	// 失败应答不带 fd
	fail := encodeReply(1, kms.Exported{})
	if err := sendMsg(fds[0], fail[:], -1); err != nil {
		t.Fatalf("sendMsg(fail): %v", err)
	}
	fd2, err := recvMsg(fds[1], buf[:])
	if err != nil {
		t.Fatalf("recvMsg(fail): %v", err)
	}
	if fd2 != -1 {
		_ = unix.Close(fd2)
		t.Errorf("失败应答不应附带 fd")
	}
}

func TestParseCapability(t *testing.T) {
	mk := func(magic, permitted uint32, extra int) []byte {
		b := make([]byte, 20+extra)
		binary.LittleEndian.PutUint32(b[0:4], magic)
		binary.LittleEndian.PutUint32(b[4:8], permitted)
		return b
	}
	const rev2Eff = vfsCapRevision2 | vfsCapFlagsEff
	const rev3Eff = vfsCapRevision3 | vfsCapFlagsEff
	cases := []struct {
		name string
		b    []byte
		want bool
	}{
		{"rev2 effective 含 CAP_SYS_ADMIN", mk(rev2Eff, 1<<21, 0), true},
		{"rev2 effective 但不含 CAP_SYS_ADMIN", mk(rev2Eff, 1<<20, 0), false},
		{"rev2 无 effective 标志", mk(vfsCapRevision2, 1<<21, 0), false},
		{"rev3 effective(带 rootid)", mk(rev3Eff, 1<<21, 4), true},
		{"rev3 长度不足", mk(rev3Eff, 1<<21, 0), false},
		{"未知 revision", mk(0x01000000|vfsCapFlagsEff, 1<<21, 0), false},
		{"太短", []byte{1, 2, 3}, false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseCapability(tt.b); got != tt.want {
				t.Errorf("parseCapability = %v,期望 %v", got, tt.want)
			}
		})
	}
}

func TestServeRejectsBadCard(t *testing.T) {
	if err := Serve("/etc/passwd", -1); err == nil {
		t.Fatal("Serve 应当拒绝非 /dev/dri/card* 的路径")
	}
}

// TestServeLive 在真实 DRM 设备上走一遍 握手 → 请求 → 应答 的完整协议:
// 非特权进程下内核隐藏 GEM handle,helper 应回失败状态;以特权进程跑测试时
// 则应导出成功。没有可用设备/扫描输出时跳过。
func TestServeLive(t *testing.T) {
	card, path, err := kms.OpenFirst()
	if err != nil {
		t.Skipf("跳过实时测试: %v", err)
	}
	s, err := card.Scanout()
	if err != nil {
		card.Close()
		t.Skipf("跳过实时测试: %s 上没有活动的扫描输出: %v", path, err)
	}
	fbID, err := card.PlaneFB(s.Plane)
	card.Close()
	if err != nil || fbID == 0 {
		t.Skipf("跳过实时测试: 取不到当前 framebuffer(%v)", err)
	}

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("socketpair: %v", err)
	}
	defer unix.Close(fds[0])
	done := make(chan error, 1)
	go func() {
		err := Serve(path, fds[1])
		_ = unix.Close(fds[1])
		done <- err
	}()

	var ver [4]byte
	if _, err := recvMsg(fds[0], ver[:]); err != nil {
		t.Fatalf("握手: %v", err)
	}
	if got := binary.LittleEndian.Uint32(ver[:]); got != ProtocolVersion {
		t.Errorf("协议版本 %d,期望 %d", got, ProtocolVersion)
	}

	var req [4]byte
	binary.LittleEndian.PutUint32(req[:], fbID)
	if err := sendMsg(fds[0], req[:], -1); err != nil {
		t.Fatalf("发送请求: %v", err)
	}
	var reply [replyLen]byte
	fd, err := recvMsg(fds[0], reply[:])
	if err != nil {
		t.Fatalf("读取应答: %v", err)
	}
	status, exp := decodeReply(&reply)
	switch status {
	case 0:
		if fd < 0 {
			t.Fatal("成功应答缺少 fd")
		}
		_ = unix.Close(fd)
		exp.FD = fd
		t.Logf("导出成功: %+v", exp)
		if exp.Width <= 0 || exp.Height <= 0 {
			t.Errorf("导出结果异常: %+v", exp)
		}
	case 1:
		if fd >= 0 {
			_ = unix.Close(fd)
		}
		t.Logf("非特权进程(预期):helper 回失败状态,对应 kms.ErrHidden")
	default:
		t.Errorf("未知 status %d", status)
	}

	_ = unix.Close(fds[0]) // 挂断 → Serve 读到 EOF 退出
	if err := <-done; err != nil {
		t.Errorf("Serve: %v", err)
	}
}
