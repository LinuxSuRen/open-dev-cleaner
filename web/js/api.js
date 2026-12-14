/* Open Dev Cleaner — HTTP + SSE access layer.
 * All requests go through this module so error handling and streaming stay
 * in one place; components never touch fetch directly. */
(function () {
  'use strict';

  class ApiError extends Error {
    constructor(message, code, status) {
      super(message);
      this.name = 'ApiError';
      this.code = code || 'unknown';
      this.status = status || 0;
    }
  }

  async function toApiError(res) {
    let text = '';
    try { text = await res.text(); } catch (e) { /* body already gone */ }
    let payload = null;
    if (text) {
      try { payload = JSON.parse(text); } catch (e) { /* plain text error */ }
    }
    const fromBody = payload && (typeof payload.error === 'string'
      ? payload.error
      : (payload.error && payload.error.message));
    const raw = fromBody || (text ? text.trim().slice(0, 200) : '');
    return new ApiError(raw || '请求失败（HTTP ' + res.status + '）', 'http_' + res.status, res.status);
  }

  async function request(path, options) {
    const opts = options || {};
    const timeout = opts.timeout === 0 ? 0 : (opts.timeout || 15000);
    const ctrl = typeof AbortController !== 'undefined' ? new AbortController() : null;
    const timer = ctrl && timeout > 0 ? setTimeout(function () { ctrl.abort(); }, timeout) : null;
    try {
      const res = await fetch(path, {
        method: opts.method || 'GET',
        headers: opts.body ? { 'Content-Type': 'application/json' } : undefined,
        body: opts.body ? JSON.stringify(opts.body) : undefined,
        signal: ctrl ? ctrl.signal : undefined,
      });
      if (!res.ok) throw await toApiError(res);
      if (opts.stream) return res;
      const text = await res.text();
      if (!text) return null;
      try { return JSON.parse(text); } catch (e) { return text; }
    } catch (e) {
      if (e instanceof ApiError) throw e;
      if (e && e.name === 'AbortError') throw new ApiError('请求超时，请稍后重试', 'timeout');
      throw new ApiError('无法连接后端服务，请确认程序仍在运行', 'network');
    } finally {
      if (timer) clearTimeout(timer);
    }
  }

  // streamSSE consumes the server's `data: {...}\n\n` frames. fetch is used
  // instead of EventSource so POST requests (migrations) stream too.
  async function streamSSE(path, options) {
    const opts = options || {};
    if (!opts.onEvent) throw new ApiError('缺少事件处理函数', 'usage');
    const res = await request(path, {
      method: opts.method || 'GET',
      body: opts.body,
      stream: true,
      timeout: 0,
    });
    if (!res.body) throw new ApiError('当前浏览器不支持流式响应', 'stream');
    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buffer = '';
    try {
      for (;;) {
        const chunk = await reader.read();
        if (chunk.done) break;
        buffer += decoder.decode(chunk.value, { stream: true });
        for (;;) {
          const idx = buffer.indexOf('\n\n');
          if (idx < 0) break;
          const frame = buffer.slice(0, idx);
          buffer = buffer.slice(idx + 2);
          for (const line of frame.split('\n')) {
            if (!line.startsWith('data: ')) continue;
            let data;
            try { data = JSON.parse(line.slice(6)); } catch (e) { continue; }
            opts.onEvent(data);
          }
        }
      }
    } finally {
      try { reader.releaseLock(); } catch (e) { /* already released */ }
    }
  }

  function planMigrations(onEvent) {
    return streamSSE('/api/migrations', { onEvent: onEvent });
  }

  function runMigration(payload, onEvent) {
    return streamSSE('/api/migrations', { method: 'POST', body: payload, onEvent: onEvent });
  }

  window.ODCApi = { ApiError, request, streamSSE, planMigrations, runMigration };
})();
