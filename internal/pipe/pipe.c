// PipeWire 音频的 C 端 shim:线程循环 + stream + 环形缓冲(condvar),
// Go 侧(internal/pipe/pipe.go)做 io.Reader/Writer 封装。
#define _GNU_SOURCE
#include "pipe.h"

#include <errno.h>
#include <pthread.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

#include <pipewire/pipewire.h>
#include <spa/param/audio/format-utils.h>

static void set_err(char *err, size_t errlen, const char *fmt, ...) {
	if (!err || errlen == 0) return;
	va_list ap;
	va_start(ap, fmt);
	vsnprintf(err, errlen, fmt, ap);
	va_end(ap);
}

static void init_pw(void) {
	static char name[] = "chatterbox";
	static char *argv[] = {name, NULL};
	int argc = 1;
	char **av = argv;
	pw_init(&argc, &av);
}

static pthread_once_t init_once = PTHREAD_ONCE_INIT;

static size_t ring_min(size_t a, size_t b) { return a < b ? a : b; }

/* 环形字节缓冲 + 互斥/条件变量。
   closed=1 表示流关闭或出错,err 非空表示出错原因(正常关闭为空)。 */
struct ring {
	pthread_mutex_t mu;
	pthread_cond_t cond;
	uint8_t *buf;
	size_t cap, head, len;
	int closed;
	char err[256];
};

static int ring_init(struct ring *r, size_t cap) {
	memset(r, 0, sizeof(*r));
	if (pthread_mutex_init(&r->mu, NULL) != 0) return -1;
	if (pthread_cond_init(&r->cond, NULL) != 0) {
		pthread_mutex_destroy(&r->mu);
		return -1;
	}
	r->buf = malloc(cap);
	if (!r->buf) {
		pthread_cond_destroy(&r->cond);
		pthread_mutex_destroy(&r->mu);
		return -1;
	}
	r->cap = cap;
	return 0;
}

static void ring_destroy(struct ring *r) {
	free(r->buf);
	pthread_cond_destroy(&r->cond);
	pthread_mutex_destroy(&r->mu);
}

static void ring_deadline(struct timespec *ts, int timeout_ms) {
	clock_gettime(CLOCK_REALTIME, ts);
	ts->tv_sec += timeout_ms / 1000;
	ts->tv_nsec += (long)(timeout_ms % 1000) * 1000000L;
	if (ts->tv_nsec >= 1000000000L) {
		ts->tv_sec++;
		ts->tv_nsec -= 1000000000L;
	}
}

/* 采集回调侧:写环形缓冲;空间不够丢最旧字节(保最新音频)。 */
static void ring_push_drop(struct ring *r, const uint8_t *src, size_t n) {
	if (n == 0) return;
	if (n > r->cap) {
		src += n - r->cap;
		n = r->cap;
	}
	pthread_mutex_lock(&r->mu);
	size_t free = r->cap - r->len;
	if (n > free) {
		size_t drop = n - free;
		r->head = (r->head + drop) % r->cap;
		r->len -= drop;
	}
	size_t tail = (r->head + r->len) % r->cap;
	size_t first = ring_min(n, r->cap - tail);
	memcpy(r->buf + tail, src, first);
	if (n > first) memcpy(r->buf, src + first, n - first);
	r->len += n;
	pthread_cond_broadcast(&r->cond);
	pthread_mutex_unlock(&r->mu);
}

/* 采集读端:等数据,最多等 timeout_ms(-1 一直等,0 不等待)。
   返回 >0 字节数;0 超时;-1 已关闭/出错。 */
static long ring_pop_wait(struct ring *r, void *dst, size_t want, int timeout_ms) {
	pthread_mutex_lock(&r->mu);
	if (timeout_ms == 0) {
		/* 不等 */
	} else if (timeout_ms < 0) {
		while (r->len == 0 && !r->closed) pthread_cond_wait(&r->cond, &r->mu);
	} else {
		struct timespec deadline;
		ring_deadline(&deadline, timeout_ms);
		while (r->len == 0 && !r->closed) {
			if (pthread_cond_timedwait(&r->cond, &r->mu, &deadline) == ETIMEDOUT) break;
		}
	}
	if (r->len == 0) {
		int closed = r->closed;
		pthread_mutex_unlock(&r->mu);
		return closed ? -1 : 0;
	}
	size_t n = ring_min(want, r->len);
	size_t first = ring_min(n, r->cap - r->head);
	memcpy(dst, r->buf + r->head, first);
	if (n > first) memcpy((uint8_t *)dst + first, r->buf, n - first);
	r->head = (r->head + n) % r->cap;
	r->len -= n;
	pthread_cond_broadcast(&r->cond);
	pthread_mutex_unlock(&r->mu);
	return (long)n;
}

/* 播放写端:等空间,最多等 timeout_ms(-1 一直等,0 不等待)。
   返回实际写入字节数(>0);0 超时;-1 已关闭。 */
static long ring_push_wait(struct ring *r, const void *src, size_t n, int timeout_ms) {
	if (n == 0) return 0;
	const uint8_t *p = src;
	pthread_mutex_lock(&r->mu);
	if (timeout_ms == 0) {
		/* 不等 */
	} else if (timeout_ms < 0) {
		while (r->len == r->cap && !r->closed) pthread_cond_wait(&r->cond, &r->mu);
	} else {
		struct timespec deadline;
		ring_deadline(&deadline, timeout_ms);
		while (r->len == r->cap && !r->closed) {
			if (pthread_cond_timedwait(&r->cond, &r->mu, &deadline) == ETIMEDOUT) break;
		}
	}
	if (r->closed) {
		pthread_mutex_unlock(&r->mu);
		return -1;
	}
	size_t space = r->cap - r->len;
	if (space == 0) {
		pthread_mutex_unlock(&r->mu);
		return 0;
	}
	size_t take = ring_min(n, space);
	size_t tail = (r->head + r->len) % r->cap;
	size_t first = ring_min(take, r->cap - tail);
	memcpy(r->buf + tail, p, first);
	if (take > first) memcpy(r->buf, p + first, take - first);
	r->len += take;
	pthread_cond_broadcast(&r->cond);
	pthread_mutex_unlock(&r->mu);
	return (long)take;
}

/* 播放回调侧:非阻塞取最多 want 字节。 */
static size_t ring_pop_nowait(struct ring *r, uint8_t *dst, size_t want) {
	pthread_mutex_lock(&r->mu);
	size_t n = ring_min(want, r->len);
	if (n > 0) {
		size_t first = ring_min(n, r->cap - r->head);
		memcpy(dst, r->buf + r->head, first);
		if (n > first) memcpy(dst + first, r->buf, n - first);
		r->head = (r->head + n) % r->cap;
		r->len -= n;
		pthread_cond_broadcast(&r->cond);
	}
	pthread_mutex_unlock(&r->mu);
	return n;
}

static void ring_close(struct ring *r) {
	pthread_mutex_lock(&r->mu);
	r->closed = 1;
	pthread_cond_broadcast(&r->cond);
	pthread_mutex_unlock(&r->mu);
}

static void ring_fail(struct ring *r, const char *msg) {
	pthread_mutex_lock(&r->mu);
	if (!r->closed) {
		r->closed = 1;
		if (msg) snprintf(r->err, sizeof(r->err), "%s", msg);
	}
	pthread_cond_broadcast(&r->cond);
	pthread_mutex_unlock(&r->mu);
}

/* ---------------- 麦克风采集 ---------------- */

struct pw_mic {
	struct pw_thread_loop *loop;
	struct pw_context *context;
	struct pw_core *core;
	struct pw_stream *stream;
	struct spa_hook listener;
	struct ring ring;
	int started;
};

static void mic_state_changed(void *data, enum pw_stream_state old,
                              enum pw_stream_state state, const char *error) {
	struct pw_mic *m = data;
	(void)old;
	if (state == PW_STREAM_STATE_ERROR)
		ring_fail(&m->ring, error ? error : "stream error");
}

static void mic_process(void *data) {
	struct pw_mic *m = data;
	struct pw_buffer *b = pw_stream_dequeue_buffer(m->stream);
	if (!b) return;
	struct spa_buffer *buf = b->buffer;
	struct spa_data *d = &buf->datas[0];
	if (d->data && d->chunk && d->chunk->size > 0 &&
	    (uint64_t)d->chunk->offset + d->chunk->size <= d->maxsize)
		ring_push_drop(&m->ring, (const uint8_t *)d->data + d->chunk->offset, d->chunk->size);
	pw_stream_queue_buffer(m->stream, b);
}

static const struct pw_stream_events mic_events = {
	PW_VERSION_STREAM_EVENTS,
	.state_changed = mic_state_changed,
	.process = mic_process,
};

pw_mic *pw_mic_new(const char *target, uint32_t rate, uint32_t channels,
                   char *err, size_t errlen) {
	if (rate == 0 || channels == 0) {
		set_err(err, errlen, "rate/channels 不能为 0");
		return NULL;
	}
	pthread_once(&init_once, init_pw);
	struct pw_mic *m = calloc(1, sizeof(*m));
	if (!m) {
		set_err(err, errlen, "内存不足");
		return NULL;
	}
	if (ring_init(&m->ring, 256 * 1024) != 0) {
		set_err(err, errlen, "初始化环形缓冲失败");
		free(m);
		return NULL;
	}
	int locked = 0;
	m->loop = pw_thread_loop_new("chatterbox-mic", NULL);
	if (!m->loop) {
		set_err(err, errlen, "pw_thread_loop_new 失败");
		goto fail;
	}
	pw_thread_loop_lock(m->loop);
	locked = 1;
	m->context = pw_context_new(pw_thread_loop_get_loop(m->loop), NULL, 0);
	if (!m->context) {
		set_err(err, errlen, "pw_context_new 失败");
		goto fail;
	}
	m->core = pw_context_connect(m->context, NULL, 0);
	if (!m->core) {
		set_err(err, errlen, "连接 PipeWire 失败(pipewire 守护进程在运行吗?)");
		goto fail;
	}
	struct pw_properties *props = pw_properties_new(
		PW_KEY_MEDIA_TYPE, "Audio",
		PW_KEY_MEDIA_CATEGORY, "Capture",
		PW_KEY_MEDIA_ROLE, "Communication",
		NULL);
	if (target && target[0])
		pw_properties_set(props, PW_KEY_TARGET_OBJECT, target);
	m->stream = pw_stream_new(m->core, "chatterbox-mic", props);
	if (!m->stream) {
		set_err(err, errlen, "pw_stream_new 失败");
		goto fail;
	}
	pw_stream_add_listener(m->stream, &m->listener, &mic_events, m);

	uint8_t pod[512];
	struct spa_pod_builder b = SPA_POD_BUILDER_INIT(pod, sizeof(pod));
	struct spa_audio_info_raw info;
	memset(&info, 0, sizeof(info));
	info.format = SPA_AUDIO_FORMAT_S16_LE;
	info.rate = rate;
	info.channels = channels;
	if (channels == 1) info.position[0] = SPA_AUDIO_CHANNEL_MONO;
	const struct spa_pod *params[1];
	params[0] = spa_format_audio_raw_build(&b, SPA_PARAM_EnumFormat, &info);
	if (!params[0]) {
		set_err(err, errlen, "构造音频格式参数失败");
		goto fail;
	}
	int rc = pw_stream_connect(m->stream, PW_DIRECTION_INPUT, PW_ID_ANY,
	                           PW_STREAM_FLAG_AUTOCONNECT | PW_STREAM_FLAG_MAP_BUFFERS,
	                           params, 1);
	if (rc < 0) {
		set_err(err, errlen, "pw_stream_connect 失败: %d", rc);
		goto fail;
	}
	pw_thread_loop_unlock(m->loop);
	locked = 0;
	if (pw_thread_loop_start(m->loop) < 0) {
		set_err(err, errlen, "pw_thread_loop_start 失败");
		goto fail;
	}
	m->started = 1;
	return m;

fail:
	if (locked) pw_thread_loop_unlock(m->loop);
	pw_mic_close(m);
	return NULL;
}

long pw_mic_read(pw_mic *m, void *buf, size_t len, int timeout_ms) {
	return ring_pop_wait(&m->ring, buf, len, timeout_ms);
}

const char *pw_mic_error(pw_mic *m) {
	pthread_mutex_lock(&m->ring.mu);
	const char *e = m->ring.err;
	pthread_mutex_unlock(&m->ring.mu);
	return e;
}

void pw_mic_close(pw_mic *m) {
	if (!m) return;
	ring_close(&m->ring);
	if (m->loop) {
		if (m->started) pw_thread_loop_stop(m->loop);
		pw_thread_loop_lock(m->loop);
		if (m->stream) pw_stream_destroy(m->stream);
		if (m->core) pw_core_disconnect(m->core);
		if (m->context) pw_context_destroy(m->context);
		pw_thread_loop_unlock(m->loop);
		pw_thread_loop_destroy(m->loop);
	}
	ring_destroy(&m->ring);
	free(m);
}

/* ---------------- 播放 ---------------- */

struct pw_play {
	struct pw_thread_loop *loop;
	struct pw_context *context;
	struct pw_core *core;
	struct pw_stream *stream;
	struct spa_hook listener;
	struct ring ring;
	int started;
	int drained; /* 本次 drain 完成(drained 回调),由 ring.mu 保护 */
	uint32_t stride; /* 每帧字节数 = channels * 2 */
};

static void play_state_changed(void *data, enum pw_stream_state old,
                               enum pw_stream_state state, const char *error) {
	struct pw_play *p = data;
	(void)old;
	if (state == PW_STREAM_STATE_ERROR)
		ring_fail(&p->ring, error ? error : "stream error");
}

static void play_process(void *data) {
	struct pw_play *p = data;
	struct pw_buffer *b = pw_stream_dequeue_buffer(p->stream);
	if (!b) return;
	struct spa_buffer *buf = b->buffer;
	struct spa_data *d = &buf->datas[0];
	if (!d->data) {
		pw_stream_queue_buffer(p->stream, b);
		return;
	}
	uint32_t want = d->maxsize;
	if (b->requested > 0) {
		uint64_t bytes = b->requested * p->stride;
		if (bytes < want) want = (uint32_t)bytes;
	}
	if (want == 0) {
		pw_stream_queue_buffer(p->stream, b);
		return;
	}
	size_t got = ring_pop_nowait(&p->ring, d->data, want);
	if (got < want) memset((uint8_t *)d->data + got, 0, want - got);
	d->chunk->offset = 0;
	d->chunk->stride = (int32_t)p->stride;
	d->chunk->size = want;
	d->chunk->flags = 0;
	b->size = want / p->stride; /* 帧数,用于时间信息 */
	pw_stream_queue_buffer(p->stream, b);
}

static void play_drained(void *data) {
	struct pw_play *p = data;
	pthread_mutex_lock(&p->ring.mu);
	p->drained = 1;
	pthread_cond_broadcast(&p->ring.cond);
	pthread_mutex_unlock(&p->ring.mu);
}

static const struct pw_stream_events play_events = {
	PW_VERSION_STREAM_EVENTS,
	.state_changed = play_state_changed,
	.process = play_process,
	.drained = play_drained,
};

pw_play *pw_play_new(const char *target, uint32_t rate, uint32_t channels,
                     char *err, size_t errlen) {
	if (rate == 0 || channels == 0) {
		set_err(err, errlen, "rate/channels 不能为 0");
		return NULL;
	}
	pthread_once(&init_once, init_pw);
	struct pw_play *p = calloc(1, sizeof(*p));
	if (!p) {
		set_err(err, errlen, "内存不足");
		return NULL;
	}
	if (ring_init(&p->ring, 256 * 1024) != 0) {
		set_err(err, errlen, "初始化环形缓冲失败");
		free(p);
		return NULL;
	}
	p->stride = channels * 2; /* S16LE */
	int locked = 0;
	p->loop = pw_thread_loop_new("chatterbox-play", NULL);
	if (!p->loop) {
		set_err(err, errlen, "pw_thread_loop_new 失败");
		goto fail;
	}
	pw_thread_loop_lock(p->loop);
	locked = 1;
	p->context = pw_context_new(pw_thread_loop_get_loop(p->loop), NULL, 0);
	if (!p->context) {
		set_err(err, errlen, "pw_context_new 失败");
		goto fail;
	}
	p->core = pw_context_connect(p->context, NULL, 0);
	if (!p->core) {
		set_err(err, errlen, "连接 PipeWire 失败(pipewire 守护进程在运行吗?)");
		goto fail;
	}
	struct pw_properties *props = pw_properties_new(
		PW_KEY_MEDIA_TYPE, "Audio",
		PW_KEY_MEDIA_CATEGORY, "Playback",
		PW_KEY_MEDIA_ROLE, "Communication",
		NULL);
	if (target && target[0])
		pw_properties_set(props, PW_KEY_TARGET_OBJECT, target);
	p->stream = pw_stream_new(p->core, "chatterbox-play", props);
	if (!p->stream) {
		set_err(err, errlen, "pw_stream_new 失败");
		goto fail;
	}
	pw_stream_add_listener(p->stream, &p->listener, &play_events, p);

	uint8_t pod[512];
	struct spa_pod_builder b = SPA_POD_BUILDER_INIT(pod, sizeof(pod));
	struct spa_audio_info_raw info;
	memset(&info, 0, sizeof(info));
	info.format = SPA_AUDIO_FORMAT_S16_LE;
	info.rate = rate;
	info.channels = channels;
	if (channels == 1) info.position[0] = SPA_AUDIO_CHANNEL_MONO;
	const struct spa_pod *params[1];
	params[0] = spa_format_audio_raw_build(&b, SPA_PARAM_EnumFormat, &info);
	if (!params[0]) {
		set_err(err, errlen, "构造音频格式参数失败");
		goto fail;
	}
	int rc = pw_stream_connect(p->stream, PW_DIRECTION_OUTPUT, PW_ID_ANY,
	                           PW_STREAM_FLAG_AUTOCONNECT | PW_STREAM_FLAG_MAP_BUFFERS,
	                           params, 1);
	if (rc < 0) {
		set_err(err, errlen, "pw_stream_connect 失败: %d", rc);
		goto fail;
	}
	pw_thread_loop_unlock(p->loop);
	locked = 0;
	if (pw_thread_loop_start(p->loop) < 0) {
		set_err(err, errlen, "pw_thread_loop_start 失败");
		goto fail;
	}
	p->started = 1;
	return p;

fail:
	if (locked) pw_thread_loop_unlock(p->loop);
	pw_play_close(p);
	return NULL;
}

long pw_play_write(pw_play *p, const void *buf, size_t len, int timeout_ms) {
	return ring_push_wait(&p->ring, buf, len, timeout_ms);
}

const char *pw_play_error(pw_play *p) {
	pthread_mutex_lock(&p->ring.mu);
	const char *e = p->ring.err;
	pthread_mutex_unlock(&p->ring.mu);
	return e;
}

int pw_play_drain(pw_play *p, char *err, size_t errlen) {
	/* 先等写入环形缓冲的数据被播放回调取走(最多 5s) */
	pthread_mutex_lock(&p->ring.mu);
	struct timespec deadline;
	ring_deadline(&deadline, 5000);
	while (p->ring.len > 0 && !p->ring.closed) {
		if (pthread_cond_timedwait(&p->ring.cond, &p->ring.mu, &deadline) == ETIMEDOUT) break;
	}
	int closed = p->ring.closed;
	p->drained = 0;
	pthread_mutex_unlock(&p->ring.mu);
	if (closed) {
		set_err(err, errlen, "播放流已关闭");
		return -1;
	}
	/* flush + drain:等队列里剩下的缓冲播完(drained 回调,最多 5s)。
	   注意 flush(drain=true) 之后流会停在 PAUSED,必须 set_active 恢复,
	   否则下一次 Write 永远等不到 process 回调(环形缓冲写满后死等)。 */
	pw_thread_loop_lock(p->loop);
	int rc = pw_stream_flush(p->stream, true);
	pw_thread_loop_unlock(p->loop);
	if (rc < 0) {
		set_err(err, errlen, "pw_stream_flush 失败: %d", rc);
		return -1;
	}
	pthread_mutex_lock(&p->ring.mu);
	ring_deadline(&deadline, 5000);
	while (!p->drained && !p->ring.closed) {
		if (pthread_cond_timedwait(&p->ring.cond, &p->ring.mu, &deadline) == ETIMEDOUT) break;
	}
	closed = p->ring.closed;
	pthread_mutex_unlock(&p->ring.mu);
	pw_thread_loop_lock(p->loop);
	pw_stream_set_active(p->stream, true);
	pw_thread_loop_unlock(p->loop);
	if (closed) {
		set_err(err, errlen, "播放流已关闭");
		return -1;
	}
	return 0;
}

void pw_play_close(pw_play *p) {
	if (!p) return;
	ring_close(&p->ring);
	if (p->loop) {
		if (p->started) pw_thread_loop_stop(p->loop);
		pw_thread_loop_lock(p->loop);
		if (p->stream) pw_stream_destroy(p->stream);
		if (p->core) pw_core_disconnect(p->core);
		if (p->context) pw_context_destroy(p->context);
		pw_thread_loop_unlock(p->loop);
		pw_thread_loop_destroy(p->loop);
	}
	ring_destroy(&p->ring);
	free(p);
}
