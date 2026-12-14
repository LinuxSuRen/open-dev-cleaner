/* global shared helpers + components (registered on window.Vue) */
(function () {
  'use strict';

  const RISK_LABELS = { safe: '安全', caution: '谨慎', high: '高风险', dangerous: '危险' };
  const STATUS_LABELS = { ready: '可迁移', migrated: '已迁移', blocked: '不可迁移' };
  const TOOL_ICONS = {
    docker: '🐳', go: '🐹', node: '🟢', java: '☕', python: '🐍', rust: '🦀',
    workspace: '📁', ollama: '🦙', editor: '🧑‍💻', apps: '🧩', browser: '🌐', os: '⚙️',
    ai: '🤖', versions: '🔧', dotnet: '🟣', kube: '☸️', mobile: '📱',
  };

  window.ODC = {
    RISK_LABELS,
    STATUS_LABELS,
    TOOL_ICONS,
    riskLabel(r) { return RISK_LABELS[r] || r; },
    statusLabel(s) { return STATUS_LABELS[s] || s; },
    toolIcon(tool) { return TOOL_ICONS[tool] || '📦'; },
    // Join a directory and a child name with the platform separator inferred
    // from the base path (Windows drive letters and UNC paths use "\").
    pathJoin(base, name) {
      if (!base) return name;
      if (/[\\/]$/.test(base)) return base + name;
      const windows = /^[A-Za-z]:[\\/]/.test(base) || (base.indexOf('\\') >= 0 && base.indexOf('/') < 0);
      return base + (windows ? '\\' : '/') + name;
    },
    fmtSize(n) {
      if (n == null || isNaN(n)) return '-';
      if (n < 1024) return n + ' B';
      const units = ['KB', 'MB', 'GB', 'TB', 'PB'];
      let v = n, i = -1;
      do { v /= 1024; i++; } while (v >= 1024 && i < units.length - 1);
      return (v >= 100 ? v.toFixed(0) : v.toFixed(1)) + ' ' + units[i];
    },
    fmtNum(n) { return (n || 0).toLocaleString('zh-CN'); },
  };

  const { createApp, reactive } = Vue;

  /* ---------- RiskBadge ---------- */
  window.ODCRiskBadge = {
    name: 'RiskBadge',
    props: { risk: String, label: String },
    computed: {
      text() { return this.label || ODC.riskLabel(this.risk); },
    },
    template: '<span class="badge" :class="risk">{{ text }}</span>',
  };

  /* ---------- TargetRow (recursive) ---------- */
  window.OdcTargetRow = {
    name: 'TargetRow',
    props: {
      target: { type: Object, required: true },
      selection: { type: Object, required: true },
      parentSelected: { type: Boolean, default: false },
    },
    data() { return { expanded: false }; },
    computed: {
      checked: {
        get() { return !!this.selection[this.target.id]; },
        set(v) { if (v) this.selection[this.target.id] = true; else delete this.selection[this.target.id]; },
      },
      sumSize() { return this.target.size; },
      childCount() { return (this.target.items || []).length; },
      icon() { return ODC.toolIcon(this.target.tool); },
    },
    methods: {
      fmt: ODC.fmtSize,
      fmtNum: ODC.fmtNum,
      toggleExpand() { this.expanded = !this.expanded; },
    },
    template: `
      <div>
        <div class="target-row" :class="{ disabled: !target.available }">
          <input v-if="target.available" type="checkbox" v-model="checked">
          <input v-else type="checkbox" disabled>
          <div class="t-body">
            <div class="t-title-row">
              <span class="t-title">{{ target.title }}</span>
              <risk-badge :risk="target.risk"></risk-badge>
              <span class="badge cat">{{ target.category }}</span>
              <button v-if="childCount" class="expand-btn" @click="toggleExpand">
                {{ expanded ? '▾ 收起' : '▸ 展开' }} {{ childCount }} 项
              </button>
            </div>
            <div class="t-desc">{{ target.description }}</div>
            <div v-if="target.path" class="t-path" :title="target.path">{{ target.path }}</div>
            <div v-if="target.note" class="row-note" :class="{ warn: !target.available }">ⓘ {{ target.note }}</div>
          </div>
          <div class="t-size">
            {{ fmt(sumSize) }}
            <span v-if="target.count" class="t-files">{{ fmtNum(target.count) }} 个文件</span>
          </div>
        </div>
        <div v-if="expanded && childCount" class="children">
          <odc-target-row
            v-for="c in target.items" :key="c.id"
            :target="c" :selection="selection"
            :parent-selected="parentSelected || checked">
          </odc-target-row>
        </div>
      </div>
    `,
    components: { 'risk-badge': window.ODCRiskBadge },
  };
  // allow self reference
  window.OdcTargetRow.components['odc-target-row'] = window.OdcTargetRow;

  /* ---------- ToolSection ---------- */
  window.OdcToolSection = {
    name: 'ToolSection',
    props: {
      toolKey: String, toolTitle: String, targets: Array, selection: Object,
    },
    computed: {
      totalSize() { return this.targets.reduce((a, t) => a + (t.size || 0), 0); },
      icon() { return ODC.toolIcon(this.toolKey); },
    },
    methods: {
      fmt: ODC.fmtSize,
      allChecked() {
        const avail = this.targets.filter((t) => t.available);
        return avail.length > 0 && avail.every((t) => this.selection[t.id]);
      },
      toggleAll() {
        const on = !this.allChecked();
        for (const t of this.targets) {
          if (!t.available) continue;
          if (on) this.selection[t.id] = true;
          else delete this.selection[t.id];
        }
      },
    },
    template: `
      <div class="tool-section" :id="'sec-' + toolKey" :data-section="toolKey">
        <div class="tool-head">
          <input type="checkbox" :checked="allChecked()" @change="toggleAll">
          <span class="icon">{{ icon }}</span>
          <span class="name">{{ toolTitle }}</span>
          <span class="meta">{{ targets.length }} 项</span>
          <span class="size">{{ fmt(totalSize) }}</span>
        </div>
        <odc-target-row v-for="t in targets" :key="t.id" :target="t" :selection="selection">
        </odc-target-row>
      </div>
    `,
    components: { 'odc-target-row': window.OdcTargetRow },
  };

  /* ---------- MigrateView (cache directory migration) ---------- */
  window.OdcMigrateView = {
    name: 'MigrateView',
    props: {
      disks: { type: Array, default: () => [] },
    },
    emits: ['refresh-disks'],
    data() {
      return {
        candidates: [],
        planning: false,
        plannedOnce: false,
        progress: '',
        planError: '',
        targetRoot: localStorage.getItem('odc-migrate-target') || '',
        selection: reactive({}),
        showConfirm: false,
        action: 'migrate',
        pending: [],
        running: false,
        showLog: false,
        logs: [],
        done: false,
        summaryText: '',
        results: [],
      };
    },
    computed: {
      selected() {
        return this.candidates.filter((c) => this.selection[c.id] && c.status === 'ready');
      },
      selectedSize() { return this.selected.reduce((a, c) => a + (c.size || 0), 0); },
      canMigrate() {
        return !this.running && this.selected.length > 0 && this.isAbsPath(this.targetRoot);
      },
      pendingSize() { return this.pending.reduce((a, c) => a + (c.size || 0), 0); },
      pendingHasDocker() { return this.pending.some((c) => c.tool === 'docker'); },
      targetVolume() {
        if (!this.targetRoot) return null;
        const norm = (p) => p.replace(/\\/g, '/').replace(/\/+$/, '').toLowerCase();
        const t = norm(this.targetRoot);
        let best = null;
        for (const d of this.disks) {
          const dp = norm(d.path);
          if (dp === '' || t === dp || t.startsWith(dp + '/')) {
            if (!best || d.path.length > best.path.length) best = d;
          }
        }
        return best;
      },
      targetFreeText() {
        return this.targetVolume && this.targetVolume.free ? ODC.fmtSize(this.targetVolume.free) : '';
      },
      suggestions() {
        const out = [];
        for (const d of this.disks) {
          if (!d.free || d.free < 1024 * 1024 * 1024) continue;
          if (d.kind === 'remote' || d.kind === 'readonly' || d.kind === 'cdrom') continue;
          out.push({
            path: ODC.pathJoin(d.path, 'dev-cache'),
            freeText: ODC.fmtSize(d.free),
            free: d.free,
          });
        }
        return out.sort((a, b) => b.free - a.free).slice(0, 3);
      },
      groups() {
        const out = [];
        const map = new Map();
        for (const c of this.candidates) {
          let g = map.get(c.tool);
          if (!g) {
            g = { tool: c.tool, title: c.toolTitle, items: [], totalSize: 0 };
            map.set(c.tool, g);
            out.push(g);
          }
          g.items.push(c);
          g.totalSize += c.size || 0;
        }
        return out;
      },
      planSummary() {
        const total = this.candidates.reduce((a, c) => a + (c.size || 0), 0);
        const migrated = this.candidates.filter((c) => c.status === 'migrated').length;
        return { total, migrated };
      },
    },
    methods: {
      fmt: ODC.fmtSize,
      fmtNum: ODC.fmtNum,
      statusLabel: ODC.statusLabel,
      icon(tool) { return ODC.toolIcon(tool); },

      isAbsPath(p) {
        const v = (p || '').trim();
        if (!v) return false;
        return /^[A-Za-z]:[\\/]/.test(v) || v.startsWith('\\\\') || v.startsWith('/');
      },

      ensurePlan() {
        if (!this.plannedOnce && !this.planning && !this.running) this.plan();
      },

      async plan() {
        if (this.planning || this.running) return;
        this.planning = true;
        this.planError = '';
        this.progress = '正在统计缓存大小…';
        this.candidates = [];
        this.results = [];
        this.done = false;
        this.summaryText = '';
        for (const k of Object.keys(this.selection)) delete this.selection[k];
        let gotDone = false;
        try {
          await ODCApi.planMigrations((ev) => {
            if (ev.type === 'progress') {
              this.progress = ev.message || '';
            } else if (ev.type === 'candidate' && ev.candidate) {
              this.candidates.push(ev.candidate);
              if (ev.candidate.status === 'ready') this.selection[ev.candidate.id] = true;
            } else if (ev.type === 'done') {
              gotDone = true;
            }
          });
          if (!gotDone) {
            this.planError = '扫描连接中断,请重新扫描';
          }
        } catch (e) {
          this.planError = e.message || '扫描可迁移缓存失败';
        } finally {
          this.planning = false;
          this.plannedOnce = true;
          this.progress = '';
        }
      },

      clearSelection() {
        for (const k of Object.keys(this.selection)) delete this.selection[k];
      },

      openConfirm() {
        if (!this.canMigrate) return;
        this.action = 'migrate';
        this.pending = this.selected.slice();
        this.showConfirm = true;
      },
      askRevert(c) {
        this.action = 'revert';
        this.pending = [c];
        this.showConfirm = true;
      },
      closeConfirm() {
        if (!this.running) this.showConfirm = false;
      },
      closeLog() {
        if (!this.running) this.showLog = false;
      },

      logClass(msg) {
        if (msg.startsWith('[失败]') || msg.startsWith('[错误]')) return 'err';
        if (msg.startsWith('[警告]') || msg.startsWith('[提示]')) return 'warn';
        if (msg.startsWith('[完成]') || msg.startsWith('[迁移]') || msg.startsWith('[迁回]')) return 'ok';
        return '';
      },

      async execute() {
        if (this.running) return;
        this.showConfirm = false;
        this.showLog = true;
        this.running = true;
        this.done = false;
        this.logs = [];
        this.results = [];
        this.summaryText = '';
        const revert = this.action === 'revert';
        const log = (msg) => this.logs.push({ msg, cls: this.logClass(msg) });
        const payload = { ids: this.pending.map((c) => c.id), confirm: true };
        if (revert) payload.action = 'revert';
        else payload.targetRoot = this.targetRoot.trim();

        log((revert ? '开始迁回 ' : '开始迁移 ') + this.pending.length + ' 项…');
        let gotDone = false;
        try {
          await ODCApi.runMigration(payload, (ev) => {
            if (ev.type === 'log') {
              log(ev.message || '');
            } else if (ev.type === 'result' && ev.result) {
              this.results.push(ev.result);
              this.applyResult(ev.result);
            } else if (ev.type === 'done') {
              gotDone = true;
              this.summaryText = ev.message || '';
              log(ev.message || '完成');
            }
          });
          if (!this.summaryText) {
            this.summaryText = gotDone
              ? (revert ? '迁回完成' : '迁移完成')
              : '连接中断,请重新扫描确认迁移结果';
          }
          if (!gotDone) {
            log('连接中断: 未收到完成事件,请重新扫描确认迁移结果');
          }
        } catch (e) {
          log('请求失败: ' + (e.message || e));
          this.summaryText = '操作失败，请查看日志';
        } finally {
          this.running = false;
          this.done = true;
          this.$emit('refresh-disks');
        }
      },

      applyResult(res) {
        const c = this.candidates.find((x) => x.id === res.id);
        if (!c) return;
        if (!res.ok) {
          c.note = res.message || '操作失败';
          return;
        }
        delete this.selection[c.id];
        if (this.action === 'revert') {
          c.status = 'ready';
          c.migratedTo = '';
          c.recorded = false;
          c.note = '';
          return;
        }
        c.status = 'migrated';
        c.migratedTo = res.to || c.migratedTo;
        c.recorded = !!res.recorded;
        c.note = '';
      },
    },
    watch: {
      targetRoot(v) {
        localStorage.setItem('odc-migrate-target', v || '');
      },
    },
    template: `
      <div class="migrate-view">
        <div class="migrate-hero">
          <div>
            <h2>缓存目录迁移</h2>
            <p>把占空间的开发缓存搬到更大的分区,原路径留下链接,工具照常使用。
              全程「复制 → 校验 → 切换」,中断不会丢数据。</p>
          </div>
          <button class="btn primary" :disabled="planning || running" @click="plan">
            {{ planning ? '扫描中…' : (candidates.length ? '重新扫描' : '扫描可迁移缓存') }}
          </button>
        </div>

        <div v-if="planError" class="scan-progress migrate-error">⚠️ {{ planError }}</div>
        <div v-if="planning || progress" class="scan-progress">
          <span v-if="planning" class="spinner"></span>
          <span>{{ progress || '正在统计缓存大小…' }}</span>
        </div>

        <div class="dest-card">
          <label class="dest-label" for="odc-target-root">迁移目标根目录</label>
          <div class="dest-row">
            <input id="odc-target-root" v-model.trim="targetRoot" class="dest-input"
              placeholder="例如 /data/dev-cache 或 D:\\dev-cache" spellcheck="false"
              autocomplete="off" :disabled="running">
            <span v-if="targetFreeText" class="dest-free">目标分区剩余 {{ targetFreeText }}</span>
          </div>
          <div class="dest-hint">
            每个工具会在该目录下建立子目录(go-build、go-mod、npm-cache、docker),请选择空间足够的分区。
          </div>
          <div v-if="suggestions.length" class="suggestions">
            <span class="suggestions-label">建议位置:</span>
            <button v-for="s in suggestions" :key="s.path" class="chip"
              :class="{ active: targetRoot === s.path }" :title="s.path"
              :disabled="running" @click="targetRoot = s.path">
              {{ s.path }} · 剩余 {{ s.freeText }}
            </button>
          </div>
        </div>

        <div v-if="candidates.length" class="migrate-summary">
          <span>共 <b>{{ candidates.length }}</b> 项缓存,合计 <b>{{ fmt(planSummary.total) }}</b></span>
          <span v-if="planSummary.migrated">已迁移 <b>{{ planSummary.migrated }}</b> 项</span>
          <span>勾选后可一次性迁移,已迁移项可单独迁回</span>
        </div>

        <div v-if="candidates.length" class="migrate-list">
          <div class="migrate-tool" v-for="g in groups" :key="g.tool">
            <div class="migrate-tool-head">
              <span class="icon">{{ icon(g.tool) }}</span>
              <span class="name">{{ g.title }}</span>
              <span class="meta">{{ g.items.length }} 项</span>
              <span class="size">{{ fmt(g.totalSize) }}</span>
            </div>
            <div v-for="c in g.items" :key="c.id" class="migrate-row"
              :class="{ blocked: c.status === 'blocked', migrated: c.status === 'migrated' }">
              <input v-if="c.status === 'ready'" type="checkbox" v-model="selection[c.id]" :disabled="running">
              <input v-else type="checkbox" disabled>
              <div class="m-body">
                <div class="m-title-row">
                  <span class="m-title">{{ c.title }}</span>
                  <span class="status-badge" :class="c.status">{{ statusLabel(c.status) }}</span>
                  <span class="badge cat">{{ c.category }}</span>
                </div>
                <div class="m-desc">{{ c.description }}</div>
                <div class="m-path" :title="c.path">{{ c.path }}</div>
                <div v-if="c.status === 'migrated' && c.migratedTo" class="m-target">
                  已迁移到 <code>{{ c.migratedTo }}</code>
                </div>
                <div v-if="c.note" class="row-note" :class="{ warn: c.status !== 'ready' }">ⓘ {{ c.note }}</div>
              </div>
              <div class="m-side">
                <div class="m-size">{{ fmt(c.size) }}</div>
                <div v-if="c.count" class="t-files">{{ fmtNum(c.count) }} 个文件</div>
                <button v-if="c.status === 'migrated' && c.recorded" class="btn small"
                  :disabled="running" @click="askRevert(c)">迁回</button>
              </div>
            </div>
          </div>
        </div>

        <div v-else-if="plannedOnce && !planning && !planError" class="empty-state">
          <div class="big">📦</div>
          <p>没有发现可迁移的缓存</p>
          <p style="margin-top:0">Go / npm / Docker 的缓存目录都不存在,或已经迁移过</p>
          <button class="btn primary" @click="plan">重新扫描</button>
        </div>

        <footer v-if="candidates.length" class="clean-bar">
          <div class="sel-info">
            <div class="big">已选 {{ selected.length }} 项 · 约 {{ fmt(selectedSize) }}</div>
            <div class="sub">
              {{ !targetRoot ? '请先填写迁移目标根目录'
                : (isAbsPath(targetRoot) ? '目标: ' + targetRoot : '请填写绝对路径,例如 /data/dev-cache') }}
            </div>
          </div>
          <button class="btn" :disabled="running" @click="clearSelection">清空选择</button>
          <button class="btn primary" :disabled="!canMigrate" @click="openConfirm">开始迁移</button>
        </footer>

        <div v-if="showConfirm" class="modal-mask" @click.self="closeConfirm">
          <div class="modal">
            <div class="modal-head">
              {{ action === 'revert' ? '📦 确认迁回' : '📦 确认迁移' }}
            </div>
            <div class="modal-body">
              <p v-if="action === 'migrate'">
                即将把 <b>{{ pending.length }}</b> 项缓存迁移到
                <code>{{ targetRoot }}</code>,共约 <b>{{ fmt(pendingSize) }}</b>:
              </p>
              <p v-else>
                即将把 <b>{{ pending.length }}</b> 项缓存迁回原路径:
              </p>
              <ul class="confirm-list">
                <li v-for="c in pending" :key="c.id">
                  <span>{{ c.title }}</span>
                  <span class="sz">{{ fmt(c.size) }}</span>
                </li>
              </ul>
              <p class="modal-tip">
                迁移采用「复制 → 校验 → 切换」:只有校验通过才会移除原数据并建立链接。
                迁移期间请不要关闭本程序{{ targetFreeText ? ',目标分区剩余 ' + targetFreeText : '' }}。
              </p>
              <div v-if="pendingHasDocker" class="danger-zone">
                Docker 数据目录迁移会停止并重启 Docker 守护进程,期间容器不可用。
                请确认已停止所有运行中的容器,并了解操作需要 root 权限。
              </div>
            </div>
            <div class="modal-foot">
              <button class="btn" :disabled="running" @click="closeConfirm">取消</button>
              <button class="btn primary" :disabled="running" @click="execute">
                {{ action === 'revert' ? '确认迁回' : '开始迁移' }}
              </button>
            </div>
          </div>
        </div>

        <div v-if="showLog" class="modal-mask">
          <div class="modal">
            <div class="modal-head">
              <span v-if="running" class="spinner"></span>
              {{ running ? '正在处理…' : (done ? (action === 'revert' ? '迁回完成' : '迁移完成') : '操作日志') }}
            </div>
            <div class="modal-body">
              <div class="log-view">
                <div v-for="(l, i) in logs" :key="i" class="log-line" :class="l.cls">{{ l.msg }}</div>
              </div>
              <p v-if="done && summaryText" style="margin-bottom:0">✅ {{ summaryText }}</p>
            </div>
            <div class="modal-foot">
              <button v-if="done" class="btn" @click="closeLog">关闭</button>
              <button v-if="done" class="btn primary" @click="closeLog(); plan()">重新扫描</button>
            </div>
          </div>
        </div>
      </div>
    `,
  };
})();
