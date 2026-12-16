#ifndef CHATTERBOX_PIPE_H
#define CHATTERBOX_PIPE_H

#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef struct pw_mic pw_mic;
typedef struct pw_play pw_play;

/* 打开 PipeWire 麦克风采集流:输出 S16LE(小端 16 位)交织 PCM。
   target 非空时用 target.object 固定节点(SteamOS 上如 "Built-in Audio Capture"),
   空 = 默认源(SteamOS 上默认即系统 loopback,带 AEC/降噪)。 */
pw_mic *pw_mic_new(const char *target, uint32_t rate, uint32_t channels,
                   char *err, size_t errlen);
/* 读 PCM:最多等 timeout_ms(0 = 不等待,-1 = 一直等)。
   返回 >0 读到的字节数;0 超时;-1 流已关闭或出错(用 pw_mic_error 取原因,空串=正常关闭)。 */
long pw_mic_read(pw_mic *m, void *buf, size_t len, int timeout_ms);
const char *pw_mic_error(pw_mic *m);
void pw_mic_close(pw_mic *m);

/* 打开 PipeWire 播放流:输入 S16LE 交织 PCM,连默认输出(或 target)。 */
pw_play *pw_play_new(const char *target, uint32_t rate, uint32_t channels,
                     char *err, size_t errlen);
/* 写 PCM:最多等 timeout_ms 腾出环形缓冲空间。
   返回 >0 写入字节数;0 超时;-1 已关闭或出错(同 pw_play_error)。 */
long pw_play_write(pw_play *p, const void *buf, size_t len, int timeout_ms);
/* 等已写入的音频播放完(排空)。成功返回 0。 */
int pw_play_drain(pw_play *p, char *err, size_t errlen);
const char *pw_play_error(pw_play *p);
void pw_play_close(pw_play *p);

#ifdef __cplusplus
}
#endif

#endif
