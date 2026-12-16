//go:build linux && (amd64 || arm64)

// Package grab 让主程序不必自己持有 CAP_SYS_ADMIN 也能把 framebuffer
// 导出成 dmabuf:一个 root 所有、带 cap_sys_admin 的小 helper
// (chatterbox-grab,装在 ~/.local/lib/chatterbox/)只做这一件事,
// 经 socketpair 与主程序对话。
//
// 协议(小端;SOCK_SEQPACKET,一条消息一帧):
//
//	helper → 主程序:u32 版本号(ProtocolVersion)
//	主程序 → helper:u32 framebuffer id
//	helper → 主程序:32 字节应答
//		[status u32, width u32, height u32, fourcc u32, pitch u32, offset u32, modifier u64]
//		status=0 时经 SCM_RIGHTS 附带 dmabuf fd
//
// 机制参考 framecorder(src/grab.rs),代码为本项目自行实现;两端的
// DRM ioctl 都在 internal/kms 里(ExportFB)。
package grab

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"chatterbox/internal/kms"
)

// ProtocolVersion 是线协议版本;改动消息格式时递增。
const ProtocolVersion uint32 = 1

const (
	replyLen = 32

	vfsCapRevisionMask = 0xff000000
	vfsCapRevision2    = 0x02000000
	vfsCapRevision3    = 0x03000000
	vfsCapFlagsEff     = 0x000001
	capSysAdmin        = 21
)

// HelperPath 返回 helper 的安装路径(~/.local/lib/chatterbox/chatterbox-grab)。
func HelperPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".local", "lib", "chatterbox", "chatterbox-grab")
}

// HelperReady 判断 helper 是否就位:存在于标准路径、root 所有,且持有
// CAP_SYS_ADMIN 能力位(即已按 scripts/install-helper.sh 安装并解锁)。
func HelperReady() bool {
	path := HelperPath()
	if path == "" {
		return false
	}
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return false
	}
	if st.Uid != 0 || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return false
	}
	return hasCapSysAdmin(path)
}

func hasCapSysAdmin(path string) bool {
	buf := make([]byte, 24) // vfs_cap_data 最大 24 字节(revision 3)
	n, err := unix.Getxattr(path, "security.capability", buf)
	if err != nil {
		return false
	}
	return parseCapability(buf[:n])
}

// parseCapability 解析 security.capability xattr 的 vfs_cap_data(见内核
// include/uapi/linux/capability.h):revision 2/3、带 EFFECTIVE 标志、
// permitted 集合含 CAP_SYS_ADMIN(21)。
func parseCapability(b []byte) bool {
	if len(b) < 20 {
		return false
	}
	magic := binary.LittleEndian.Uint32(b[0:4])
	switch magic & vfsCapRevisionMask {
	case vfsCapRevision2:
	case vfsCapRevision3:
		if len(b) < 24 {
			return false
		}
	default:
		return false
	}
	if magic&vfsCapFlagsEff == 0 {
		return false
	}
	permitted := binary.LittleEndian.Uint32(b[4:8]) // data[0].permitted:CAP 0..31
	return permitted&(1<<capSysAdmin) != 0
}

// Grabber 是主程序侧的 helper 客户端。
type Grabber struct {
	fd  int
	cmd *exec.Cmd
}

// Start 启动 helper(card 路径作为参数)并完成版本握手。
func Start(cardPath string) (*Grabber, error) {
	helper := HelperPath()
	if helper == "" {
		return nil, errors.New("找不到 HOME,无法定位 chatterbox-grab")
	}
	if _, err := os.Stat(helper); err != nil {
		return nil, fmt.Errorf("helper 未安装(%s): %w;先运行 scripts/install-helper.sh", helper, err)
	}
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("创建 socketpair: %w", err)
	}
	child := os.NewFile(uintptr(fds[1]), "chatterbox-grab-stdin")
	cmd := exec.Command(helper, cardPath)
	cmd.Stdin = child
	cmd.Stderr = os.Stderr // helper 的错误信息直接透出
	if err := cmd.Start(); err != nil {
		_ = child.Close()
		_ = unix.Close(fds[0])
		return nil, fmt.Errorf("启动 %s: %w", helper, err)
	}
	_ = child.Close() // 子进程已持有自己那一端

	g := &Grabber{fd: fds[0], cmd: cmd}
	var ver [4]byte
	if _, err := recvMsg(g.fd, ver[:]); err != nil {
		_ = g.Close()
		return nil, fmt.Errorf("helper 没有应答: %w", err)
	}
	if got := binary.LittleEndian.Uint32(ver[:]); got != ProtocolVersion {
		_ = g.Close()
		return nil, fmt.Errorf("helper 协议版本 %d,需要 %d;请重新安装 helper", got, ProtocolVersion)
	}
	return g, nil
}

// Export 请求 helper 导出 fbID 对应的 framebuffer。
func (g *Grabber) Export(fbID uint32) (kms.Exported, error) {
	var req [4]byte
	binary.LittleEndian.PutUint32(req[:], fbID)
	if err := sendMsg(g.fd, req[:], -1); err != nil {
		return kms.Exported{}, fmt.Errorf("请求 helper 导出 framebuffer %d: %w", fbID, err)
	}
	var reply [replyLen]byte
	fd, err := recvMsg(g.fd, reply[:])
	if err != nil {
		return kms.Exported{}, fmt.Errorf("读取 helper 应答: %w", err)
	}
	status, exp := decodeReply(&reply)
	if status != 0 {
		if fd >= 0 {
			_ = unix.Close(fd)
		}
		return kms.Exported{}, fmt.Errorf("helper 无法导出 framebuffer %d(status %d)", fbID, status)
	}
	if fd < 0 {
		return kms.Exported{}, fmt.Errorf("helper 对 framebuffer %d 的应答缺少 dmabuf fd", fbID)
	}
	exp.FD = fd
	return exp, nil
}

// Close 挂断并等待 helper 退出。可重复调用。
func (g *Grabber) Close() error {
	if g.fd < 0 {
		return nil
	}
	_ = unix.Close(g.fd)
	g.fd = -1
	return g.cmd.Wait()
}

// Serve 是 helper 侧主循环:sockFD(通常是 stdin,即 0)连着主程序的 socketpair。
// 先发协议版本,之后循环收 4 字节 fb id、导出 dmabuf 并回 32 字节应答
// (成功时附 SCM_RIGHTS fd);主程序挂断(EOF)即返回 nil。sockFD 由调用者关闭。
func Serve(cardPath string, sockFD int) error {
	// 只允许打开 /dev/dri/card* 字符设备——带权限打开的东西越少越好。
	real, err := filepath.EvalSymlinks(cardPath)
	if err != nil {
		return fmt.Errorf("解析 %s: %w", cardPath, err)
	}
	fi, err := os.Stat(real)
	if err != nil {
		return fmt.Errorf("查看 %s: %w", real, err)
	}
	if !strings.HasPrefix(real, "/dev/dri/card") || fi.Mode()&os.ModeCharDevice == 0 {
		return fmt.Errorf("%s 不是显示设备", cardPath)
	}
	card, err := kms.Open(real)
	if err != nil {
		return err
	}
	defer card.Close()

	var ver [4]byte
	binary.LittleEndian.PutUint32(ver[:], ProtocolVersion)
	if err := sendMsg(sockFD, ver[:], -1); err != nil {
		return fmt.Errorf("发送握手: %w", err)
	}

	var req [4]byte
	for {
		fd, err := recvMsg(sockFD, req[:])
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("读取请求: %w", err)
		}
		if fd >= 0 {
			_ = unix.Close(fd) // 请求消息不该带 fd
		}
		fbID := binary.LittleEndian.Uint32(req[:])
		exp, err := card.ExportFB(fbID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "chatterbox-grab: 导出 framebuffer %d: %v\n", fbID, err)
			reply := encodeReply(1, kms.Exported{})
			if err := sendMsg(sockFD, reply[:], -1); err != nil {
				return fmt.Errorf("发送应答: %w", err)
			}
			continue
		}
		reply := encodeReply(0, exp)
		err = sendMsg(sockFD, reply[:], exp.FD)
		_ = unix.Close(exp.FD) // 内核已为接收方加了引用,这边可以关
		if err != nil {
			return fmt.Errorf("发送应答: %w", err)
		}
	}
}

func encodeReply(status uint32, e kms.Exported) [replyLen]byte {
	var r [replyLen]byte
	le := binary.LittleEndian
	le.PutUint32(r[0:4], status)
	le.PutUint32(r[4:8], uint32(e.Width))
	le.PutUint32(r[8:12], uint32(e.Height))
	le.PutUint32(r[12:16], e.PixelFormat)
	le.PutUint32(r[16:20], e.Pitch)
	le.PutUint32(r[20:24], e.Offset)
	le.PutUint64(r[24:32], e.Modifier)
	return r
}

func decodeReply(r *[replyLen]byte) (status uint32, e kms.Exported) {
	le := binary.LittleEndian
	status = le.Uint32(r[0:4])
	e.Width = int(le.Uint32(r[4:8]))
	e.Height = int(le.Uint32(r[8:12]))
	e.PixelFormat = le.Uint32(r[12:16])
	e.Pitch = le.Uint32(r[16:20])
	e.Offset = le.Uint32(r[20:24])
	e.Modifier = le.Uint64(r[24:32])
	return status, e
}

// sendMsg 发一条 SEQPACKET 消息;passFD >= 0 时经 SCM_RIGHTS 附带一个 fd。
func sendMsg(fd int, data []byte, passFD int) error {
	var oob []byte
	if passFD >= 0 {
		oob = unix.UnixRights(passFD)
	}
	for {
		err := unix.Sendmsg(fd, data, oob, nil, unix.MSG_NOSIGNAL)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return err
	}
}

// recvMsg 收一条 SEQPACKET 消息的完整内容(长度必须等于 len(buf)),
// 返回随消息带来的 fd(没有则为 -1)。EINTR 自动重试。
func recvMsg(fd int, buf []byte) (int, error) {
	oob := make([]byte, unix.CmsgSpace(4))
	for {
		n, oobn, _, _, err := unix.Recvmsg(fd, buf, oob, unix.MSG_CMSG_CLOEXEC)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return -1, err
		}
		if n == 0 {
			return -1, io.EOF
		}
		if n != len(buf) {
			return -1, fmt.Errorf("消息长度 %d,期望 %d", n, len(buf))
		}
		passed := -1
		if oobn > 0 {
			msgs, err := unix.ParseSocketControlMessage(oob[:oobn])
			if err != nil {
				return -1, fmt.Errorf("解析控制消息: %w", err)
			}
			for _, m := range msgs {
				if m.Header.Level != unix.SOL_SOCKET || m.Header.Type != unix.SCM_RIGHTS {
					continue
				}
				fds, err := unix.ParseUnixRights(&m)
				if err != nil {
					return -1, fmt.Errorf("解析 SCM_RIGHTS: %w", err)
				}
				for _, extra := range fds[1:] {
					_ = unix.Close(extra)
				}
				if len(fds) > 0 {
					passed = fds[0]
				}
			}
		}
		return passed, nil
	}
}
