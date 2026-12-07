/* 热点控制台前端（Magisk 版）：SSE 拿快照，事件委托挂操作。 */
(() => {
    'use strict';

    const $ = (id) => document.getElementById(id);

    let snap = null;
    let moduleInfo = null;
    let es = null;
    let selectedBand = '2';
    let formReady = false;
    let modalMac = null;
    let chartCache = { rx: [], tx: [] };
    let smoothMax = 1;
    let clientKey = '';

    const CAP_LABELS = {
        read_wifi: '读取 WiFi 状态',
        toggle_hotspot: '开关热点',
        configure_hotspot: '修改 SSID / 密码',
        list_clients: '客户端列表',
        kick_client: '强制断开设备',
        rate_limit: '下行限速',
        limit_up: '上行限速',
        block_mac: '按 MAC 封禁',
        per_client_traffic: '按设备流量',
        system_stats: '系统状态',
    };

    const OUI_FALLBACK = {
        'f0:18:98': 'Apple', '34:a3:95': 'Samsung', '34:ce:00': 'Xiaomi',
        '00:1b:21': 'Intel', 'b8:27:eb': 'Raspberry Pi', 'dc:a6:32': 'Raspberry Pi',
    };

    // ------------------------------------------------------------ utils

    function esc(value) {
        return String(value == null ? '' : value).replace(/[&<>"']/g, (ch) => ({
            '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
        }[ch]));
    }

    function bps(value) {
        if (value == null || Number.isNaN(value)) return '—';
        const units = ['bps', 'Kbps', 'Mbps', 'Gbps'];
        let n = Math.abs(value);
        let i = 0;
        while (n >= 1000 && i < units.length - 1) {
            n /= 1000;
            i += 1;
        }
        return `${i === 0 ? Math.round(n) : n.toFixed(n < 10 ? 2 : 1)} ${units[i]}`;
    }

    function bytes(value) {
        if (value == null || Number.isNaN(value)) return '—';
        const units = ['B', 'KB', 'MB', 'GB', 'TB'];
        let n = Math.abs(value);
        let i = 0;
        while (n >= 1024 && i < units.length - 1) {
            n /= 1024;
            i += 1;
        }
        return `${n.toFixed(n < 10 && i > 0 ? 2 : 1)} ${units[i]}`;
    }

    function dur(seconds) {
        if (seconds == null) return '—';
        const s = Math.max(0, Math.floor(seconds));
        const d = Math.floor(s / 86400);
        const h = Math.floor((s % 86400) / 3600);
        const m = Math.floor((s % 3600) / 60);
        if (d) return `${d}天 ${h}h`;
        if (h) return `${h}h ${m}m`;
        if (m) return `${m}m`;
        return `${s}s`;
    }

    function deviceLabel(brand, model) {
        const b = String(brand || '').trim();
        const m = String(model || '').trim();
        if (!m) return b || '未知设备';
        if (b && m.toLowerCase().startsWith(b.toLowerCase())) return m;
        return `${b} ${m}`.trim();
    }

    function barClass(percent) {
        if (percent == null) return '';
        if (percent >= 88) return 'danger';
        if (percent >= 72) return 'warn';
        return '';
    }

    // plugged 取值：ac / usb / wireless / unknown / none
    function plugLabel(v) {
        switch (v) {
            case 'ac': return '供电：充电器';
            case 'usb': return '供电：USB';
            case 'wireless': return '供电：无线充';
            case 'unknown': return '供电：充电中（接口未报）';
            default: return '未充电';
        }
    }

    function toast(kind, message, detail) {
        // 老代码里失败提示写的是 'bad'，样式表只有 .toast.err，红框一直没生效
        if (kind === 'bad') kind = 'err';
        const wrap = $('toasts');
        const el = document.createElement('div');
        el.className = `toast ${kind || ''}`.trim();
        el.textContent = message || '';
        if (detail) {
            const pre = document.createElement('pre');
            pre.textContent = String(detail).slice(0, 600);
            el.appendChild(pre);
        }
        wrap.appendChild(el);
        setTimeout(() => {
            el.style.opacity = '0';
            el.style.transform = 'translateY(6px)';
            el.style.transition = 'all .25s';
            setTimeout(() => el.remove(), 260);
        }, kind === 'err' ? 6000 : 3200);
    }

    // ------------------------------------------------------------ auth

    async function api(path, options) {
        const res = await fetch(path, Object.assign({
            credentials: 'same-origin',
            headers: { 'Content-Type': 'application/json' },
        }, options || {}));
        let data = {};
        try {
            data = await res.json();
        } catch (err) {
            data = {};
        }
        if (res.status === 401) {
            showLogin();
            throw new Error('登录已过期');
        }
        if (!res.ok || data.ok === false) {
            const message = data.error || data.detail || data.output || `HTTP ${res.status}`;
            const error = new Error(message);
            error.payload = data;
            throw error;
        }
        // 后端偶尔回的是"软提示"：操作成功，但有一句要告诉用户的话
        // （比如热点没开，策略先存着）。没有 output 时就用它当提示语。
        if (data && data.warning && !data.output) data.output = data.warning;
        return data;
    }

    // post 是 api 的"不抛异常"包装：路由器这类开关动作失败时要在 toast 里报出来，
    // 而不是把整个渲染流程打断。
    // 返回值和 data 平铺在一起：r.ok 判成败，r.output / r.scene 这些直接可取，
    // r.data 也保留（老代码 res.data.channels 那种写法不用改）。
    // 之前只回 {ok,data}，页面上那些 `r.output` 全是 undefined，
    // 连"保存失败"也会弹成"已保存"。
    async function post(path, body) {
        try {
            const data = await api(path, { method: 'POST', body: JSON.stringify(body || {}) });
            return Object.assign({ ok: true, data }, data);
        } catch (err) {
            const payload = err.payload || {};
            return Object.assign({ data: payload }, payload, {
                ok: false,
                error: err.message || payload.error || '操作失败',
            });
        }
    }

    // 少数"保存/切换"函数是 try/catch 写法，要抛出去才能进 catch。
    async function postMust(path, body) {
        const r = await post(path, body);
        if (!r.ok) throw new Error(r.error || '操作失败');
        return r;
    }

    // ------------------------------------------------------------ tabs
    //
    // 以前所有卡片堆在一页，手机上要滑七八屏。现在按"想看什么"分栏，
    // 卡片本身不动，只按 data-tab 显隐——不重排 DOM，事件绑定全部原样保留。
    const TAB_NAMES = {
        overview: '总览', hotspot: '热点', router: '网络策略',
        phone: '手机', scene: '场景', screen: '屏幕 · 推送', system: '系统',
    };
    let activeTab = '';

    function tabCards() {
        // 必须排除标签栏自己：.tab 按钮上也带 data-tab，一起收进来就会
        // 被 setTab 当成卡片隐藏掉——只剩当前那个按钮还在。
        return Array.from(document.querySelectorAll('#app-view [data-tab]:not(.tab)'));
    }

    // 这两个状态必须在 setTab 之前初始化：setTab 在 boot() 里就会被调用，
    // 而 boot() 的调用点在文件靠前的位置，声明放在后面会撞上 TDZ
    // （Cannot access 'phoneChart' before initialization），整个面板白屏。
    const phoneChart = { timer: 0, data: null, minutes: 360 };
    let phoneHistFilled = false;

    function setTab(id, opts) {
        const cards = tabCards();
        if (!cards.length) return;
        if (!TAB_NAMES[id]) id = 'overview';
        const first = activeTab === '';
        activeTab = id;

        cards.forEach((el) => {
            el.style.display = el.dataset.tab === id ? '' : 'none';
        });
        document.querySelectorAll('#tabs .tab').forEach((b) => {
            const on = b.dataset.tab === id;
            b.classList.toggle('on', on);
            if (on) b.setAttribute('aria-selected', 'true');
            else b.removeAttribute('aria-selected');
        });

        // 切到屏幕栏不代表"要看实时画面"，不自动起流；切走就顺手停掉，
        // 别让编码器在后台空转烧电。
        if (id !== 'screen' && typeof screenUI !== 'undefined' && screenUI.live) {
            screenLive(false);
        }
        if (id === 'phone') {
            startPhoneHistory();
            const apnSel = $('apn-select');
            if (apnSel && (!apnSel.options.length || apnSel.options[0].textContent === '读取中…')) loadAPN();
        }
        else stopPhoneHistory();
        if (id === 'screen') loadShots();
        if (id === 'system') { loadToken(); loadUpdate(); }
        if (id !== 'router') stopHistory();
        if (id === 'router') startHistory();
        if (id === 'screen') {
            loadScreen();
            // 没在看实时流的时候，进来就换一张最新的常显帧（一次 screencap，
            // 不会被当成"你在看实时画面"去点亮屏幕）。
            if (!screenUI.live) {
                const frame = $('screen-frame');
                if (frame) frame.src = `/api/screen/frame?ts=${Date.now()}`;
            }
        }

        try { localStorage.setItem('hp_tab', id); } catch (err) { /* 隐私模式 */ }
        if (!opts || !opts.fromHash) {
            try { history.replaceState(null, '', '#' + id); } catch (err) { /* file:// */ }
        }
        window.scrollTo({ top: 0, behavior: first ? 'auto' : 'smooth' });
    }

    function markTabDot(id, on) {
        const b = document.querySelector('#tabs .tab[data-tab="' + id + '"]');
        if (!b) return;
        let dot = b.querySelector('.dot');
        if (on && !dot) {
            dot = document.createElement('i');
            dot.className = 'dot';
            b.appendChild(dot);
        } else if (!on && dot) {
            dot.remove();
        }
    }

    function initTabs() {
        const bar = $('tabs');
        if (!bar) return;
        bar.addEventListener('click', (e) => {
            const btn = e.target.closest('.tab');
            if (!btn) return;
            setTab(btn.dataset.tab);
        });
        window.addEventListener('hashchange', () => {
            const id = location.hash.replace('#', '');
            if (id && id !== activeTab) setTab(id, { fromHash: true });
        });

        const byHash = location.hash.replace('#', '');
        let saved = '';
        try { saved = localStorage.getItem('hp_tab') || ''; } catch (err) { /* 忽略 */ }
        setTab(TAB_NAMES[byHash] ? byHash : (TAB_NAMES[saved] ? saved : 'overview'));
    }

    function showLogin() {
        $('app-view').classList.add('hidden');
        $('login-view').classList.remove('hidden');
        if (es) {
            es.close();
            es = null;
        }
        setTimeout(() => $('login-input').focus(), 60);
    }

    function enterApp() {
        $('login-view').classList.add('hidden');
        $('app-view').classList.remove('hidden');
        connect();
        loadModule();
        loadAPN();
        loadChime();
        loadScreen();
        loadNotify();
        api('/api/state').then(render).catch(() => {});
    }

    async function doLogin() {
        const input = $('login-input');
        const button = $('login-btn');
        const password = input.value.trim();
        if (!password) {
            $('login-error').textContent = '请输入口令';
            return;
        }
        button.disabled = true;
        $('login-error').textContent = '';
        try {
            const res = await fetch('/api/login', {
                method: 'POST',
                credentials: 'same-origin',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ password }),
            });
            const data = await res.json().catch(() => ({}));
            if (!res.ok) throw new Error(data.error || data.detail || '登录失败');
            input.value = '';
            enterApp();
        } catch (err) {
            $('login-error').textContent = err.message;
        } finally {
            button.disabled = false;
        }
    }

    function connect() {
        if (es) es.close();
        es = new EventSource('/api/stream');
        es.onopen = () => $('live-tag').classList.remove('off');
        es.onerror = () => $('live-tag').classList.add('off');
        es.onmessage = (event) => {
            try {
                render(JSON.parse(event.data));
            } catch (err) {
                /* 单帧解析失败忽略 */
            }
        };
    }

    // ------------------------------------------------------------ module

    async function loadModule() {
        try {
            moduleInfo = await api('/api/module');
            renderModule(moduleInfo);
        } catch (err) {
            /* 未登录等情况静默 */
        }
    }

    function renderModule(info) {
        if (!info) return;
        $('module-note').textContent = `v${info.version} · ${info.arch}${info.mock ? ' · mock' : ''}`;
        $('in-panel-password').value = info.password || '';
        Array.from($('auto-seg').children).forEach((button) => {
            button.classList.toggle('on', button.dataset.auto === (info.auto_start ? '1' : '0'));
        });
        $('in-poll').value = String(info.poll_seconds || 2);
        $('module-kv').innerHTML = [
            ['面板地址', location.host],
            ['监听地址', info.listen],
            ['配置文件', info.config_path],
            ['日志文件', info.log_path],
        ].map(([k, v]) => `<div class="kv-row"><span>${esc(k)}</span><b>${esc(v)}</b></div>`).join('');
    }

    async function saveModule(payload) {
        try {
            await api('/api/module', { method: 'POST', body: JSON.stringify(payload) });
            toast('', '模块设置已保存');
            await loadModule();
        } catch (err) {
            toast('err', `保存失败：${err.message}`);
        }
    }

    async function restartPanel() {
        if (!window.confirm('重启面板进程？面板会断开约 2 秒，热点不受影响。')) return;
        try {
            const res = await api('/api/module/restart', { method: 'POST' });
            toast('', res.message || '已发送重启指令');
            setTimeout(() => window.location.reload(), 2500);
        } catch (err) {
            toast('err', `重启失败：${err.message}`);
        }
    }

    async function loadLog() {
        $('log-box').textContent = '加载中…';
        $('log-modal').classList.remove('hidden');
        await fetchLog();
    }

    // fetchLog 按 关键字 + 级别 取日志。后端先筛再截断，所以搜老问题时
    // 不会因为没有"最近 150 行里没有"而白跑一趟。
    async function fetchLog() {
        const q = ($('log-q') && $('log-q').value.trim()) || '';
        const level = ($('log-level') && $('log-level').value) || '';
        const params = new URLSearchParams({ lines: '300' });
        if (q) params.set('q', q);
        if (level) params.set('level', level);
        $('log-box').textContent = '加载中…';
        try {
            const res = await api('/api/log?' + params.toString());
            const lines = res.lines || [];
            $('log-box').textContent = lines.join('\n') || '（没有匹配的日志）';
            $('log-box').scrollTop = $('log-box').scrollHeight;
            const parts = [];
            if (q || level) parts.push(`匹配 ${res.matched || 0} / 扫描 ${res.scanned || 0} 行`);
            if (res.trimmed) parts.push('只显示最后 300 行');
            if (moduleInfo) parts.push(moduleInfo.log_path);
            $('log-sub').textContent = parts.join(' · ') || 'hotspotd.log';
        } catch (err) {
            $('log-box').textContent = `读取失败：${err.message}`;
        }
    }

    // ------------------------------------------------------------ render

    function render(s) {
        if (!s) return;
        snap = s;
        const h = s.hotspot || {};
        const d = s.device || {};
        const b = d.battery || {};
        const cfg = s.config || {};
        const backend = s.backend || {};
        const capsObj = backend.caps || {};
        const cap = capsObj.capabilities || {};

        if (!s.ready) return;

        renderPhone(s.phone);
        renderChime(s.chime);
        renderScene(s.scene);
        renderPower(s.power);
        renderWake(s.wake);
        renderDev(s.dev);
        renderUpstreamGuard(s);

        // 别的栏里有事要你管，就在标签上点个小黄点，不用逐栏翻。
        const alertLevel = s.phone && s.phone.alerts && s.phone.alerts.enabled
            ? (s.phone.alert_level || 'ok') : 'ok';
        markTabDot('phone', alertLevel !== 'ok');

        $('chip-device').textContent = deviceLabel(d.brand, d.model);
        if (capsObj.level === 'root') {
            $('chip-backend').className = 'chip chip-accent';
            $('chip-backend').textContent = `root · ${backend.name}`;
        } else if (capsObj.level === 'shell') {
            $('chip-backend').className = 'chip chip-accent';
            $('chip-backend').textContent = `shell · ${backend.name}`;
        } else {
            $('chip-backend').className = 'chip chip-warn';
            $('chip-backend').textContent = `${capsObj.level || '限制'} · ${backend.name}`;
        }

        const active = h.active;
        // 面板配置可能是空的（从没在面板里改过），此时用系统实际 SSID，
        // 否则首次打开只会看到"未命名热点"，跟手机上网热点名对不上。
        const sysSsid = (h.sys && h.sys.ssid) ? h.sys.ssid : '';
        $('hero-ssid').textContent = h.ssid || sysSsid || (active === true ? '未命名热点' : '热点未开启');
        const badge = $('hero-state');
        if (active === true) {
            badge.className = 'state-badge';
            badge.textContent = '运行中';
        } else if (active === false) {
            badge.className = 'state-badge off';
            badge.textContent = '已关闭';
        } else {
            badge.className = 'state-badge unknown';
            badge.textContent = '状态未知';
        }

        const meta = [];
        if (h.iface) meta.push(`接口 <b>${esc(h.iface)}</b>`);
        if (h.ip) meta.push(`网关 <b>${esc(h.ip)}</b>`);
        if (h.band) meta.push(`频段 <b>${esc(h.band)}</b>`);
        if (cfg.security) meta.push(`加密 <b>${esc(String(cfg.security).toUpperCase())}</b>`);
        if (h.uptime_s != null) meta.push(`已运行 <b>${dur(h.uptime_s)}</b>`);
        $('hero-meta').innerHTML = meta.join('') || '正在读取设备状态…';

        const total = h.total || {};
        $('stat-clients').textContent = (s.clients || []).length;
        $('stat-down').textContent = bps(total.tx_bps);
        $('stat-up').textContent = bps(total.rx_bps);
        $('chart-down').textContent = bps(total.tx_bps);
        $('chart-up').textContent = bps(total.rx_bps);
        $('chart-total').textContent = bytes((total.rx_total || 0) + (total.tx_total || 0));

        const toggle = $('hotspot-toggle');
        toggle.disabled = !cap.toggle_hotspot;
        if (document.activeElement !== toggle) toggle.checked = active === true;

        syncForm(cfg, cap);
        renderSoftapSys(h.sys, cfg);
        syncAutomation(s, cfg);

        const up = s.upstream || {};
        const upWifi = up.wifi || {};
        const upCell = up.cellular || {};
        const isWifi = up.type === 'wifi';
        $('upstream-note').textContent = isWifi ? 'WiFi 中继' : (up.type === 'cellular' ? '蜂窝数据' : '无上行');
        $('upstream-title').textContent = isWifi
            ? (upWifi.ssid || '已连接 WiFi')
            : (up.type === 'cellular' ? (upCell.operator || '蜂窝网络') : '未检测到上行');
        $('upstream-sub').textContent = isWifi
            ? `${upWifi.band || ''} ${upWifi.link_mbps ? `· ${upWifi.link_mbps} Mbps` : ''}`.trim()
            : (upCell.network_type || '—');
        $('upstream-icon').innerHTML = isWifi ? WIFI_ICON : CELL_ICON;

        const kv = [];
        if (isWifi) {
            kv.push(['信号强度', upWifi.rssi != null ? `${upWifi.rssi} dBm` : '—']);
            kv.push(['协商速率', upWifi.link_mbps ? `${upWifi.link_mbps} Mbps` : '—']);
            kv.push(['中心频率', upWifi.freq_mhz ? `${upWifi.freq_mhz} MHz` : '—']);
        } else {
            kv.push(['网络类型', upCell.network_type || '—']);
            kv.push(['运营商', upCell.operator || '—']);
            kv.push(['信号', upCell.dbm ? `${upCell.dbm} dBm` : (upCell.level != null ? `${upCell.level}/4` : '—')]);
        }
        if (upCell.network_type && isWifi) kv.push(['蜂窝备用', upCell.network_type]);
        $('upstream-kv').innerHTML = kv
            .map(([k, v]) => `<div class="kv-row"><span>${esc(k)}</span><b>${esc(v)}</b></div>`)
            .join('');

        $('device-model').textContent = deviceLabel(d.brand, d.model);
        $('device-android').textContent = d.android ? `Android ${d.android} · API ${d.sdk || '?'}` : '—';
        $('device-temp').textContent = b.temperature != null
            ? `电池 ${b.temperature}°C ${b.charging ? '· 充电中' : ''}` : '—';

        const pct = b.percent != null ? b.percent : 0;
        $('battery-val').textContent = b.percent != null ? b.percent : '—';
        const ring = $('battery-ring');
        ring.style.setProperty('--p', pct);
        ring.style.filter = 'none';

        const mem = d.memory || {};
        $('mem-text').textContent = mem.total_mb
            ? `${(mem.used_mb / 1024).toFixed(1)} / ${(mem.total_mb / 1024).toFixed(1)} GB · ${mem.percent}%`
            : '—';
        const memBar = $('mem-bar');
        memBar.style.width = `${Math.min(100, mem.percent || 0)}%`;
        memBar.className = `bar-fill ${barClass(mem.percent)}`;

        const storage = d.storage || {};
        $('storage-text').textContent = storage.total_gb
            ? `${storage.used_gb} / ${storage.total_gb} GB · ${storage.percent}%`
            : '—';
        const storageBar = $('storage-bar');
        storageBar.style.width = `${Math.min(100, storage.percent || 0)}%`;
        storageBar.className = `bar-fill ${barClass(storage.percent)}`;

        const cpu = d.cpu || {};
        $('cpu-text').textContent = cpu.avg_mhz
            ? `${cpu.cores} 核 · 均 ${cpu.avg_mhz} MHz` : '—';
        const cpuBars = $('cpu-bars');
        const cores = cpu.per_core_mhz || [];
        if (cpuBars.children.length !== cores.length) {
            cpuBars.innerHTML = cores.map(() => '<div class="cpu-bar" style="height:4px"></div>').join('');
        }
        const maxCore = Math.max(1, ...cores);
        Array.from(cpuBars.children).forEach((bar, i) => {
            bar.style.height = `${Math.max(4, (cores[i] / maxCore) * 32)}px`;
        });

        $('load').textContent = (d.load && d.load.load1 != null) ? d.load.load1.toFixed(2) : '—';
        $('device-note').textContent = '';
        $('thermal').textContent = (d.thermal && d.thermal.max != null) ? `${d.thermal.max}°C` : '—';
        $('uptime').textContent = dur(d.load && d.load.uptime_s);
        $('hotspot-uptime').textContent = dur(h.uptime_s);

        const list = s.clients || [];
        notifyNewClients(list);
        renderClients(list, cap);

        renderRouter(s);
        renderCaps(capsObj);
        $('caps-note').textContent = backend.error
            ? `采样异常：${backend.error}`
            : `后端 ${backend.name} · uid ${capsObj.uid != null ? capsObj.uid : '?'} · ${capsObj.iface || '热点接口未开'}`;

        chartCache = s.chart || { rx: [], tx: [] };
        drawChart();
    }

    // ---------------------------------------------------------------- 路由器策略

    let routerFilled = false;

    function renderRouter(s) {
        const p = s.router || {};
        const t = s.traffic || {};
        const ev = (s.routerEvents || []);

        if (!routerFilled) {
            $('iso-toggle').checked = !!p.isolation;
            $('join-notify').checked = p.notify_join !== false;
            $('dns-toggle').checked = !!(p.dns && p.dns.enabled);
            $('dns-server').value = (p.dns && p.dns.server) || '';
            routerFilled = true;
        }

        const mode = p.acl_mode || 'off';
        $('acl-seg').querySelectorAll('button').forEach((btn) => {
            btn.classList.toggle('on', btn.dataset.acl === mode);
        });
        $('acl-note').textContent = mode === 'white' ? '仅白名单可上网'
            : mode === 'black' ? '黑名单生效' : '不限制';

        const allowed = p.allowed || [];
        const allowBox = $('allow-list');
        if (mode === 'white') {
            allowBox.textContent = allowed.length
                ? `白名单：${allowed.map((m) => (s.config.names || {})[m] || m).join('、')}`
                : '白名单为空，此时所有设备都上不了网';
        } else {
            allowBox.textContent = `白名单已存 ${allowed.length} 台，切到白名单模式才生效`;
        }

        // 端口转发列表
        const fwd = p.forwards || [];
        $('fwd-note').textContent = fwd.length ? `${fwd.length} 条` : '未配置';
        $('fwd-list').innerHTML = fwd.length
            ? fwd.map((r) => `<div class="fwd-row" data-port="${r.port}" data-proto="${esc(r.proto)}">
                    <b>${esc(String(r.port))}</b>
                    <span>${esc(r.proto.toUpperCase())} → ${esc(r.to_ip)}:${esc(String(r.to_port))}</span>
                    <i>${esc(r.note || '')}</i>
                    <button class="mini-x" data-del="${r.port}" data-proto="${esc(r.proto)}">×</button>
                </div>`).join('')
            : '<div class="empty">还没有转发规则</div>';

        // 定时断网
        const sch = p.schedules || [];
        $('sch-note').textContent = sch.length ? `${sch.length} 条` : '未配置';
        $('sch-list').innerHTML = sch.length
            ? sch.map((x) => `<div class="sch-row${x.enabled ? '' : ' off'}" data-mac="${esc(x.mac)}" data-from="${esc(x.from)}" data-to="${esc(x.to)}">
                    <b>${esc((s.config.names || {})[x.mac] || x.mac)}</b>
                    <span>${esc(x.from)} → ${esc(x.to)}</span>
                    <i>${daysLabel(x.days)}</i>
                    <button class="mini-x" data-sch-toggle="${x.enabled ? '0' : '1'}">${x.enabled ? '停' : '开'}</button>
                    <button class="mini-x" data-sch-del="1">×</button>
                </div>`).join('')
            : '<div class="empty">还没有时段规则</div>';

        // 设备下拉：优先在线设备，名字 + IP 便于辨认
        const macSel = $('sch-mac');
        const known = (s.clients || []).slice();
        const cur = macSel.value;
        macSel.innerHTML = known.length
            ? known.map((c) => `<option value="${esc(c.mac)}">${esc((s.config.names || {})[c.mac] || c.name || c.mac)}${c.ip ? ' · ' + esc(c.ip) : ''}${c.state === 'online' ? '' : '（离线）'}</option>`).join('')
            : '<option value="">当前没有设备</option>';
        if (cur && known.some((c) => c.mac === cur)) macSel.value = cur;

        // 今日流量
        const items = t.items || [];
        $('flow-total').textContent = items.length
            ? `合计 ↓${bytes(t.down_today)} ↑${bytes(t.up_today)}`
            : '';
        $('flow-list').innerHTML = items.length
            ? items.slice(0, 8).map((it, i) => {
                const max = Math.max(1, ...items.map((x) => (x.down_today || 0) + (x.up_today || 0)));
                const w = Math.round((((it.down_today || 0) + (it.up_today || 0)) / max) * 100);
                const label = it.name || (s.config.names || {})[it.mac] || it.mac;
                return `<div class="flow-row">
                        <b>${esc(label)}</b>
                        <div class="flow-bar"><span style="width:${w}%"></span></div>
                        <i>↓${bytes(it.down_today)} ↑${bytes(it.up_today)}</i>
                    </div>`;
            }).join('')
            : '<div class="empty">今天还没有流量记录</div>';
        // "暂无接入设备"这类只是没流量，不是坏了；只有真出错才用"计数异常"。
        const softErr = t.error && /暂无|没有/.test(t.error);
        $('flow-help').textContent = t.error
            ? (softErr ? t.error : `计数异常：${t.error}`)
            : (t.installed === false && items.length
                ? '计数链未安装（可能不是 root），下面的数字来自上一次成功采样'
                : '按客户端 IP 在 iptables 上双向计数，只统计经过热点转发的真实流量，不包含手机自己的上网。');
        renderQuota(s);
        renderMaxClients(p);
        if (activeTab === 'router') {
            drawHistory();
            loadLeases(false);
        }
    }

    // ------------------------------------------------------------ 流量曲线
    //
    // 后端每分钟结一个桶（24 小时最多 1440 个点），前端画成面积图。
    // 只在"网络策略"栏可见时每 30 秒拉一次；切走就停，别让后台空转。
    const histUI = { timer: 0, data: null };

    async function loadHistory() {
        try {
            histUI.data = await api('/api/router/history?minutes=180');
            drawHistory();
        } catch (err) {
            // 曲线只是锦上添花，断了不弹错
        }
    }

    function startHistory() {
        stopHistory();
        loadHistory();
        histUI.timer = setInterval(loadHistory, 30000);
    }

    function stopHistory() {
        if (histUI.timer) {
            clearInterval(histUI.timer);
            histUI.timer = 0;
        }
    }

    function drawHistory() {
        const canvas = $('flow-chart');
        if (!canvas || !canvas.getContext) return;
        const d = histUI.data || {};
        const pts = (d.points || []).slice().sort((a, b) => a.t - b.t);

        const dpr = window.devicePixelRatio || 1;
        const cssW = Math.max(240, canvas.clientWidth || 600);
        const cssH = 120;
        if (canvas.width !== Math.round(cssW * dpr) || canvas.height !== Math.round(cssH * dpr)) {
            canvas.width = Math.round(cssW * dpr);
            canvas.height = Math.round(cssH * dpr);
        }
        const ctx = canvas.getContext('2d');
        ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
        ctx.clearRect(0, 0, cssW, cssH);

        const minutes = d.minutes || 180;
        const span = minutes * 60;
        const end = Date.now() / 1000;
        const start = end - span;
        const padT = 6, padB = 4;
        const plotH = cssH - padT - padB;

        // 三条横线做背景刻度，读得出量级又不喧宾夺主
        ctx.strokeStyle = 'rgba(255,255,255,0.07)';
        ctx.lineWidth = 1;
        for (let i = 1; i <= 3; i++) {
            const y = padT + (plotH * i) / 4;
            ctx.beginPath();
            ctx.moveTo(0, y);
            ctx.lineTo(cssW, y);
            ctx.stroke();
        }

        if (!pts.length) {
            ctx.fillStyle = 'rgba(255,255,255,0.35)';
            ctx.font = '12px system-ui, sans-serif';
            ctx.textAlign = 'center';
            ctx.fillText('还没有足够的采样，等几分钟再看', cssW / 2, cssH / 2);
            $('flow-chart-note').textContent = `最近 ${Math.round(minutes / 60)} 小时`;
            return;
        }

        const peak = Math.max(1, d.peak_down || 0, d.peak_up || 0);
        const X = (t) => Math.max(0, Math.min(cssW, ((t - start) / span) * cssW));
        const Y = (v) => padT + plotH - (Math.min(v, peak) / peak) * plotH;

        const area = (key, stroke, fill) => {
            ctx.beginPath();
            ctx.moveTo(X(pts[0].t), cssH - padB);
            pts.forEach((p) => ctx.lineTo(X(p.t), Y(p[key] || 0)));
            ctx.lineTo(X(pts[pts.length - 1].t), cssH - padB);
            ctx.closePath();
            ctx.fillStyle = fill;
            ctx.fill();

            ctx.beginPath();
            pts.forEach((p, i) => {
                const x = X(p.t), y = Y(p[key] || 0);
                if (i === 0) ctx.moveTo(x, y);
                else ctx.lineTo(x, y);
            });
            ctx.strokeStyle = stroke;
            ctx.lineWidth = 1.5;
            ctx.stroke();
        };

        area('down', 'rgba(79,156,249,0.95)', 'rgba(79,156,249,0.18)');
        area('up', 'rgba(55,201,138,0.95)', 'rgba(55,201,138,0.12)');

        // 峰值标注：单位换成人看的 B/s
        const peakDown = Math.round((d.peak_down || 0) / 60);
        $('flow-chart-note').textContent = `最近 ${Math.round(minutes / 60)} 小时 · 峰值 ↓${bytes(peakDown)}/s`;
    }

    function daysLabel(days) {
        if (!days || days.length === 7) return '每天';
        if (days.length === 5 && days.every((d) => d >= 1 && d <= 5)) return '工作日';
        if (days.length === 2 && days.includes(0) && days.includes(6)) return '周末';
        return days.map((d) => '日一二三四五六'[d]).join('');
    }

    function renderEvents(events) {
        const box = $('event-list');
        if (!events || !events.length) {
            box.innerHTML = '<div class="empty">还没有接入记录</div>';
            $('event-note').textContent = '';
            return;
        }
        $('event-note').textContent = `最近 ${events.length} 条`;
        box.innerHTML = events.slice(0, 20).map((e) => {
            const at = new Date(e.at * 1000);
            const hm = `${String(at.getHours()).padStart(2, '0')}:${String(at.getMinutes()).padStart(2, '0')}`;
            const date = `${at.getMonth() + 1}/${at.getDate()}`;
            const join = e.kind === 'join';
            return `<div class="event-row ${join ? 'in' : 'out'}">
                    <span class="dot"></span>
                    <b>${esc(e.name || e.mac)}</b>
                    <span class="ev-ip">${esc(e.ip || '')}</span>
                    <i>${join ? '接入' : '离开'} · ${date} ${hm}</i>
                </div>`;
        }).join('');
    }

    async function loadEvents() {
        try {
            const data = await api('/api/router');
            renderEvents(data.events || []);
            renderRouter(Object.assign({}, snap || {}, { router: data.policy, routerEvents: data.events }));
        } catch (e) {
            // 静默：这是辅助面板，失败不该打断主面板
        }
    }

    function syncForm(cfg, cap) {
        if (!formReady) {
            formReady = true;
            $('in-ssid').value = cfg.ssid || '';
            $('in-security').value = cfg.security || 'wpa2';
            selectedBand = cfg.band || '2';
        }
        Array.from($('band-seg').children).forEach((button) => {
            button.classList.toggle('on', button.dataset.band === String(selectedBand));
        });
        const security = $('in-security').value;
        $('pass-field').style.display = security === 'open' ? 'none' : '';
        Array.from($('band-seg').children).forEach((button) => {
            button.disabled = !cap.toggle_hotspot;
        });
        ['btn-apply', 'btn-restart', 'btn-stop'].forEach((id) => {
            $(id).disabled = !cap.toggle_hotspot;
        });
        $('cfg-note').textContent = cap.toggle_hotspot
            ? '修改会重建热点，连接会短暂中断'
            : '缺少 shell 权限，配置只能读取';
    }

    function buildRow(c) {
        return `
            <div class="client" data-mac="${esc(c.mac)}">
                <div class="sig" data-bars="0"><i></i><i></i><i></i><i></i></div>
                <div class="who">
                    <b><span class="name"></span><span class="tag new hidden">新</span><span class="tag limit hidden"></span><span class="tag block hidden"></span></b>
                    <span class="sub"></span>
                </div>
                <div class="mac"></div>
                <div class="time"></div>
                <div class="rates"><b></b><span></span></div>
                <button class="more" data-mac="${esc(c.mac)}" title="操作">⋯</button>
            </div>`;
    }

    function updateRow(node, c) {
        if (!node) return;
        const bars = c.signal_bars == null ? 0 : c.signal_bars;
        const sig = node.querySelector('.sig');
        sig.dataset.bars = String(bars);
        sig.className = bars <= 2 ? 'sig low' : 'sig';

        const vendor = c.vendor || OUI_FALLBACK[(c.mac || '').slice(0, 8)] || '';
        const label = c.name || c.hostname;
        node.querySelector('.name').textContent = label || '未知设备';
        const flow = c.today_down || c.today_up
            ? `今日 ↓${bytes(c.today_down)} ↑${bytes(c.today_up)}`
            : '';
        node.querySelector('.sub').textContent = [
            vendor,
            c.name ? c.hostname : '',
            c.ip,
            flow,
        ].filter(Boolean).join(' · ') || '地址未知';
        node.querySelector('.mac').textContent = c.mac;
        node.querySelector('.time').textContent = c.online_s != null ? dur(c.online_s) : '—';

        node.querySelector('.tag.new').classList.toggle('hidden', !c.is_new);

        const limitTag = node.querySelector('.tag.limit');
        let limitText = '';
        if (c.limit_down_kbps && c.limit_up_kbps) {
            limitText = `限 ↓${c.limit_down_kbps} ↑${c.limit_up_kbps}k`;
        } else if (c.limit_down_kbps) {
            limitText = `限 ↓${c.limit_down_kbps}k`;
        } else if (c.limit_up_kbps) {
            limitText = `限 ↑${c.limit_up_kbps}k`;
        }
        if (limitText) {
            limitTag.textContent = limitText;
            limitTag.classList.remove('hidden');
        } else {
            limitTag.classList.add('hidden');
        }
        const blockTag = node.querySelector('.tag.block');
        blockTag.textContent = '已封禁';
        blockTag.classList.toggle('hidden', !c.blocked);

        node.querySelector('.rates b').textContent = `↓ ${bps(c.tx_bps)}`;
        node.querySelector('.rates span').textContent = `↑ ${bps(c.rx_bps)}`;
    }

    function renderClients(list, cap) {
        const holder = $('client-list');
        $('clients-note').textContent = list.length
            ? `${list.length} 台设备 · 按 IP 排序`
            : (cap.list_clients ? '暂无设备连接' : '无权限读取客户端列表');

        if (!list.length) {
            clientKey = '';
            holder.innerHTML = '<div class="empty">暂无设备连接</div>';
            return;
        }

        const key = list.map((c) => c.mac).join('|');
        if (key !== clientKey) {
            clientKey = key;
            holder.innerHTML = list.map(buildRow).join('');
        }
        // 复用节点，只改数值：避免轮询重建导致点击丢失
        const nodes = new Map();
        holder.querySelectorAll('.client').forEach((node) => nodes.set(node.dataset.mac, node));
        list.forEach((c) => updateRow(nodes.get(c.mac), c));
    }

    let glFilled = false;
    let knownMacs = null;

    function syncAutomation(s, cfg) {
        const left = Number(s.auto_stop_in_s || 0);
        // 倒计时向上取整到分钟，避免"设定 25 分钟"立刻显示成 24m
        const leftText = dur(Math.ceil(left / 60) * 60);
        const badge = $('hero-autostop');
        if (left > 0) {
            badge.classList.remove('hidden');
            badge.textContent = `定时关闭 · 剩余 ${leftText}`;
        } else {
            badge.classList.add('hidden');
        }
        $('autostop-note').textContent = left > 0 ? `剩余 ${leftText}` : '未设定';

        // 全局限速输入只在首次渲染时回填，避免覆盖用户正在输入的值
        if (!glFilled) {
            const gl = cfg.global_limit || {};
            if (gl.down_kbps || gl.up_kbps) {
                $('gl-down').value = gl.down_kbps || '';
                $('gl-up').value = gl.up_kbps || '';
            }
            glFilled = true;
        }
    }

    function notifyNewClients(list) {
        const macs = list.map((c) => c.mac);
        if (knownMacs) {
            macs.filter((m) => !knownMacs.has(m)).forEach((m) => {
                const c = list.find((x) => x.mac === m) || {};
                toast('warn', `新设备接入：${c.name || c.hostname || m}`);
            });
        }
        knownMacs = new Set(macs);
    }

    function renderCaps(capsObj) {
        const cap = capsObj.capabilities || {};
        $('caps-list').innerHTML = Object.entries(CAP_LABELS).map(([key, label]) => {
            const on = Boolean(cap[key]);
            return `<div class="cap ${on ? '' : 'off'}"><span class="dot ${on ? '' : 'off'}"></span>${esc(label)}</div>`;
        }).join('');
        $('cap-notes').innerHTML = (capsObj.notes || [])
            .map((note) => `<div class="cap-note-line">${esc(note)}</div>`)
            .join('');
    }

    // ------------------------------------------------------------ chart

    const WIFI_ICON = `<svg viewBox="0 0 24 24"><path d="M3 9a15 15 0 0 1 18 0M6 12.5a10 10 0 0 1 12 0M9.5 16a5 5 0 0 1 5 0M12 19.5h.01"/></svg>`;
    const CELL_ICON = `<svg viewBox="0 0 24 24"><path d="M4 20v-3M9 20v-7M14 20v-11M19 20v-15"/></svg>`;

    function drawChart() {
        const canvas = $('chart');
        if (!canvas) return;
        const dpr = window.devicePixelRatio || 1;
        const w = canvas.clientWidth || 600;
        const h = canvas.clientHeight || 200;
        if (canvas.width !== Math.round(w * dpr) || canvas.height !== Math.round(h * dpr)) {
            canvas.width = Math.round(w * dpr);
            canvas.height = Math.round(h * dpr);
        }
        const ctx = canvas.getContext('2d');
        ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
        ctx.clearRect(0, 0, w, h);
        ctx.font = '11px ui-monospace, Menlo, monospace';

        const padL = 4;
        const padR = 4;
        const padT = 14;
        const padB = 18;
        const rx = (chartCache.rx || []).slice();
        const tx = (chartCache.tx || []).slice();
        const n = rx.length;

        ctx.strokeStyle = 'rgba(255,255,255,.055)';
        ctx.lineWidth = 1;
        for (let i = 0; i <= 3; i += 1) {
            const y = padT + ((h - padT - padB) * i) / 3;
            ctx.beginPath();
            ctx.moveTo(padL, y);
            ctx.lineTo(w - padR, y);
            ctx.stroke();
        }

        if (n < 2) {
            ctx.fillStyle = 'rgba(126,141,162,.7)';
            ctx.fillText('等待采样数据…', padL + 4, h / 2);
            return;
        }

        const peak = Math.max(1, ...rx, ...tx);
        smoothMax = Math.max(peak, smoothMax * 0.9);
        const max = smoothMax;

        const X = (i) => padL + (w - padL - padR) * (i / (n - 1));
        const Y = (v) => h - padB - (h - padT - padB) * Math.min(1, Math.max(0, v / max));

        const drawSeries = (values, stroke, fade) => {
            const pts = values.map((v, i) => [X(i), Y(v)]);
            ctx.beginPath();
            ctx.moveTo(pts[0][0], h - padB);
            pts.forEach(([x, y]) => ctx.lineTo(x, y));
            ctx.lineTo(pts[pts.length - 1][0], h - padB);
            ctx.closePath();
            const grad = ctx.createLinearGradient(0, padT, 0, h - padB);
            grad.addColorStop(0, fade);
            grad.addColorStop(1, 'rgba(0,0,0,0)');
            ctx.fillStyle = grad;
            ctx.fill();

            ctx.beginPath();
            ctx.moveTo(pts[0][0], pts[0][1]);
            for (let i = 1; i < pts.length; i += 1) {
                const prev = pts[i - 1];
                const cur = pts[i];
                ctx.quadraticCurveTo(prev[0], prev[1], (prev[0] + cur[0]) / 2, (prev[1] + cur[1]) / 2);
            }
            ctx.lineTo(pts[pts.length - 1][0], pts[pts.length - 1][1]);
            ctx.strokeStyle = stroke;
            ctx.lineWidth = 1.5;
            ctx.lineJoin = 'round';
            ctx.stroke();
        };

        drawSeries(tx, 'rgba(77,159,255,.9)', 'rgba(77,159,255,.20)');
        drawSeries(rx, 'rgba(47,224,160,.9)', 'rgba(47,224,160,.16)');

        ctx.fillStyle = 'rgba(184,203,224,.55)';
        ctx.fillText(bps(max), padL + 2, padT - 3);

        ctx.fillStyle = 'rgba(86,98,112,.9)';
        ctx.textAlign = 'right';
        ctx.fillText('近 1 分钟', w - padR, h - 4);
        ctx.textAlign = 'left';
    }

    // ------------------------------------------------------------ actions

    function applyHotspot() {
        const ssid = $('in-ssid').value.trim();
        const security = $('in-security').value;
        const password = $('in-password').value;
        const band = selectedBand;

        if (!ssid) {
            toast('err', '热点名称不能为空');
            return;
        }
        runAction('保存并重启热点', () => api('/api/hotspot/start', {
            method: 'POST',
            body: JSON.stringify({ ssid, security, password, band }),
        }), true);
    }

    const ACTION_BUTTONS = [
        'btn-apply', 'btn-restart', 'btn-stop',
        'm-kick', 'm-limit-apply', 'm-name-save', 'm-block',
        'btn-global-limit', 'btn-autostop', 'btn-autostop-cancel',
    ];

    function refreshActionAvailability() {
        const cap = ((snap && snap.backend && snap.backend.caps) || {}).capabilities || {};
        const rules = {
            'btn-apply': 'toggle_hotspot',
            'btn-restart': 'toggle_hotspot',
            'btn-stop': 'toggle_hotspot',
            'btn-autostop': 'toggle_hotspot',
            'btn-autostop-cancel': 'toggle_hotspot',
            'm-kick': 'kick_client',
            'm-limit-apply': 'rate_limit',
            'btn-global-limit': 'rate_limit',
            'm-block': 'block_mac',
        };
        Object.entries(rules).forEach(([id, key]) => {
            const el = $(id);
            if (el) el.disabled = !cap[key];
        });
        // 备注只是本地配置，不依赖任何系统权限
        if ($('m-name-save')) $('m-name-save').disabled = false;
    }

    async function runAction(label, fn, clearPassword) {
        ACTION_BUTTONS.forEach((id) => {
            const el = $(id);
            if (el) el.disabled = true;
        });
        try {
            const result = await fn();
            if (result && result.ok === false) throw new Error(result.error || '操作失败');
            toast('', `${label}已下发`);
            if (result && result.hint) toast('warn', result.hint);
            if (clearPassword) $('in-password').value = '';
            if (!formReady) formReady = true;
        } catch (err) {
            const payload = err.payload || {};
            toast('err', `${label}失败：${err.message}`, payload.output || payload.error);
        } finally {
            refreshActionAvailability();
            api('/api/state').then(render).catch(() => {});
        }
    }

    function openModal(mac) {
        const client = ((snap && snap.clients) || []).find((c) => c.mac === mac);
        if (!client) return;
        modalMac = mac;

        $('m-title').textContent = client.name || client.hostname || '未知设备';
        $('m-sub').textContent = `${client.mac} · ${client.ip || '无 IP'}`;
        $('m-name').value = client.name || '';
        $('m-limit-down').value = client.limit_down_kbps || '';
        $('m-limit-up').value = client.limit_up_kbps || '';

        const vendor = client.vendor || '未知厂商';
        $('m-info').innerHTML = [
            ['厂商', vendor],
            ['信号', client.rssi != null ? `${client.rssi} dBm` : '—'],
            ['在线时长', client.online_s != null ? dur(client.online_s) : '—'],
            ['下行累计', bytes(client.tx_total)],
            ['上行累计', bytes(client.rx_total)],
            ['状态', client.blocked ? '已封禁' : (client.state === 'idle' ? '空闲（ARP 未刷新）' : '在线')],
        ].map(([k, v]) => `<div class="kv-row"><span>${esc(k)}</span><b>${esc(v)}</b></div>`).join('');

        const cap = (snap.backend.caps.capabilities) || {};
        $('m-kick').disabled = !cap.kick_client;
        $('m-limit-apply').disabled = !cap.rate_limit;
        $('m-block').disabled = !cap.block_mac;
        $('m-kick').title = cap.kick_client ? '' : '需要 root 权限';
        $('m-limit-apply').title = cap.rate_limit ? '' : '需要 root 权限';
        $('m-block').title = cap.block_mac ? '' : '需要 root + iptables';
        $('m-block').textContent = client.blocked ? '解除封禁' : '封禁设备';

        $('modal').classList.remove('hidden');
    }

    function closeModal() {
        $('modal').classList.add('hidden');
        modalMac = null;
    }

    // ------------------------------------------------------------ phone

    let phoneFormReady = false;

    function renderPhone(p) {
        if (!p) return;
        const b = p.battery || {};
        const sig = p.signal || {};
        const charge = p.charge || {};
        const alerts = p.alerts || {};
        const level = p.alert_level || 'ok';

        const levelText = { ok: '正常', low: '偏低', critical: '很低', emergency: '告急' }[level] || '正常';
        $('phone-level').textContent = b.ok ? `当前 ${b.level}% · ${levelText}` : (b.error || '读取失败');
        $('phone-level').className = 'dim' + (level === 'emergency' ? ' danger' : level === 'critical' ? ' warn' : '');

        $('phone-note').textContent = b.ok
            ? `${b.status_text || '—'} · ${b.temp_c ? b.temp_c.toFixed(1) + '℃' : '—'} · ${plugLabel(b.plugged)}`
            : (b.error || '电量读取失败');

        // 告警表单只在第一次或未改动时回填，避免用户正在输入被 SSE 覆盖
        if (!phoneFormReady) {
            $('alert-enabled').checked = alerts.enabled !== false;
            $('alert-warn').value = alerts.warn || 30;
            $('alert-critical').value = alerts.critical || 15;
            $('alert-emergency').value = alerts.emergency != null ? alerts.emergency : 5;
            $('alert-renotify').value = alerts.renotify_min || 15;
            $('charge-enabled').checked = charge.enabled === true;
            $('charge-stop').value = charge.stop_at || 80;
            $('charge-resume').value = charge.resume_at || 75;
            $('charge-interval').value = charge.min_interval_min != null ? charge.min_interval_min : 10;
            const tg = charge.temp_guard || {};
            $('temp-enabled').checked = tg.enabled === true;
            $('temp-stop').value = tg.stop_at || 40;
            $('temp-resume').value = tg.resume_at || 36;
            $('temp-interval').value = tg.min_interval_min != null ? tg.min_interval_min : 5;
            const sc = charge.smart_charge || {};
            $('smart-enabled').checked = sc.enabled === true;
            $('smart-target').value = sc.target || 80;
            $('smart-from').value = sc.from || '23:00';
            $('smart-to').value = sc.to || '07:00';
            $('smart-lead').value = sc.fill_lead_min != null ? sc.fill_lead_min : 60;
            $('smart-hyst').value = sc.hysteresis || 5;
            $('smart-cool').value = sc.cool_down_c || 0;
            phoneFormReady = true;
        }

        const log = (p.alert_log || []).slice(-6).reverse().join('\n');
        $('alert-log').textContent = log || '暂无告警记录';

        // 信号
        const bars = $('signal-bars');
        let barHtml = '';
        for (let i = 0; i < 4; i += 1) {
            const on = Number(sig.level) >= i + 1 ? ' on' : '';
            barHtml += `<i class="signal-bar${on}"></i>`;
        }
        bars.innerHTML = barHtml;
        $('signal-level').textContent = !sig.ok
            ? '—'
            : (sig.data_reg === 'OUT_OF_SERVICE' ? '无服务' : `${sig.level}/4`);
        const kv = [];
        const row = (k, v) => kv.push(`<div class="kv-row"><span>${k}</span><b>${v}</b></div>`);
        if (sig.operator) row('运营商', esc(sig.operator));
        if (sig.network_type) row('网络', esc(sig.network_type));
        if (sig.rsrp != null && sig.rsrp < 0) row('RSRP', `${sig.rsrp} dBm`);
        if (sig.rsrq != null && sig.rsrq < 0) row('RSRQ', `${sig.rsrq} dB`);
        // SINR 是 dB，可以略大于 0（好的时候 20+），但不能是 2147483647 这种哨兵值。
        if (sig.sinr != null && sig.sinr > 0 && sig.sinr < 100) row('SINR', `${sig.sinr} dB`);
        if (sig.sim_state) row('SIM', esc(sig.sim_state));
        if (sig.data_state) row('数据', esc(sig.data_state));
        // 小区那几行：网慢的时候第一件事就是看落在哪个频段、哪个小区，
        // 是不是被漫游/5G 锚点坑了。
        const reg = [];
        if (sig.data_reg) reg.push('数据 ' + esc(sig.data_reg));
        if (sig.voice_reg) reg.push('语音 ' + esc(sig.voice_reg));
        if (reg.length) row('注册', reg.join(' · '));
        if (sig.roaming) row('漫游', esc(sig.roaming === 'NOT_ROAMING' ? '否' : sig.roaming));
        const cell = [];
        if (sig.band) cell.push(esc(sig.band));
        if (sig.bandwidth_khz) cell.push((sig.bandwidth_khz / 1000).toFixed(1) + ' MHz');
        if (sig.cell_id) cell.push('CI ' + esc(sig.cell_id));
        if (sig.pci) cell.push('PCI ' + esc(sig.pci));
        if (sig.tac) cell.push('TAC ' + esc(sig.tac));
        if (cell.length) row('小区', cell.join(' · '));
        const nr = [];
        if (sig.nr_state) nr.push(esc(sig.nr_state));
        nr.push(sig.nr_available ? '可用' : '不可用');
        if (sig.radio) nr.push('射频 ' + esc(sig.radio));
        row('5G', nr.join(' · '));
        if (sig.hint) kv.unshift(`<div class="kv-row"><span class="warn-text">${esc(sig.hint)}</span></div>`);
        $('signal-kv').innerHTML = kv.length ? kv.join('') : `<span class="dim">${esc(sig.error || '没有读到移动网络信息')}</span>`;

        // 充电保护
        if (charge.node) {
            const bits = [charge.node, charge.stopped ? '当前已停充' : '未停充'];
            if (charge.cooldown) bits.push(charge.cooldown);
            if (charge.last_stop_at) bits.push(`上次停充 ${charge.last_stop_at}`);
            if (charge.last_resume_at) bits.push(`上次恢复 ${charge.last_resume_at}`);
            if (charge.rewrites > 0) bits.push(`系统改回 ${charge.rewrites} 次已重写`);
            const note = $('charge-note');
            note.textContent = bits.join(' · ');
            note.title = charge.hint || '';
            // 后台轮询每 5 秒一轮，超过 20 秒没心跳说明卡住了，
            // 这时冷却/停充都不会推进，得让用户看见。
            if (charge.tick_ago_s != null && charge.tick_ago_s > 20) {
                note.textContent += ` · ⚠ 后台轮询已 ${charge.tick_ago_s} 秒没动静`;
                note.style.color = 'var(--amber)';
            } else {
                note.style.color = '';
            }
        } else {
            $('charge-note').textContent = charge.hint || '本机没有可写的停充节点';
        }

        // 充电温控
        const tg = charge.temp_guard || {};
        $('temp-cur').textContent = b.temp_c != null ? `${Number(b.temp_c).toFixed(1)}℃` : '—';
        const bits = [];
        if (tg.enabled) {
            bits.push(`${tg.stop_at}℃ 停充 / ${tg.resume_at}℃ 恢复`);
            bits.push(charge.temp_hold ? '当前因温度已停充' : '未因温度停充');
            bits.push(`冷却 ${tg.min_interval_min} 分钟`);
        } else {
            bits.push('未开启');
        }
        $('temp-note').textContent = bits.join(' · ');

        // 智慧充电
        const sc = charge.smart_charge || {};
        $('smart-state').textContent = sc.enabled ? (sc.in_window ? '保护时段内' : '时段外·不干预') : '未开启';
        const smartBits = [];
        if (sc.enabled) {
            const eff = sc.effective != null ? sc.effective : sc.target;
            const effText = eff !== sc.target ? `${sc.target}%（高温降到 ${eff}%）` : `${sc.target}%`;
            smartBits.push(`${sc.from}~${sc.to} 保持 ${effText}`);
            smartBits.push(`${sc.to} 前 ${sc.fill_lead_min} 分钟放行充满`);
            smartBits.push(charge.smart_hold ? '当前是智慧充电在拦' : '未拦充');
            if (sc.cool_down_c > 0) smartBits.push(`${sc.cool_down_c}℃ 起目标下调`);
        } else {
            smartBits.push('关闭中，充电不受时段限制');
        }
        $('smart-note').textContent = smartBits.join(' · ');
    }

    async function saveTempGuard() {
        const body = {
            enabled: $('temp-enabled').checked,
            stop_at: Number($('temp-stop').value) || 40,
            resume_at: Number($('temp-resume').value) || 36,
            min_interval_min: Number($('temp-interval').value) || 5,
        };
        const button = $('btn-temp-save');
        button.disabled = true;
        try {
            const data = await api('/api/phone/tempguard', { method: 'POST', body: JSON.stringify(body) });
            toast('ok', data.output || '已保存');
            phoneFormReady = false;
        } catch (err) {
            toast('err', err.message);
        } finally {
            button.disabled = false;
        }
    }

    async function saveSmart() {
        const body = {
            enabled: $('smart-enabled').checked,
            target: Number($('smart-target').value) || 80,
            from: $('smart-from').value.trim() || '23:00',
            to: $('smart-to').value.trim() || '07:00',
            fill_lead_min: Number($('smart-lead').value) || 0,
            hysteresis: Number($('smart-hyst').value) || 5,
            cool_down_c: Number($('smart-cool').value) || 0,
        };
        const button = $('btn-smart-save');
        button.disabled = true;
        try {
            const data = await api('/api/phone/smart', { method: 'POST', body: JSON.stringify(body) });
            toast('ok', data.output || '已保存');
            phoneFormReady = false;
        } catch (err) {
            toast('err', err.message);
        } finally {
            button.disabled = false;
        }
    }

    async function loadAPN() {
        const select = $('apn-select');
        if (!select) return;
        // 先占位：空 <select> 在页面上只有一个小方块，看起来像坏了
        if (!select.options.length) select.innerHTML = '<option value="0">读取中…</option>';
        try {
            const data = await api('/api/phone/apn');
            const list = data.list || [];
            if (data.error) {
                $('apn-note').textContent = data.error;
            } else {
                $('apn-note').textContent = `共 ${list.length} 条，当前：${(list.find((x) => x.current) || {}).name || '未知'}`;
            }
            const orig = $('apn-original');
            if (orig) {
                if (data.original && data.original.apn) {
                    const cur = (list.find((x) => x.current) || {});
                    const same = cur.apn === data.original.apn;
                    orig.hidden = false;
                    orig.textContent = same
                        ? `已备份原始 APN：${data.original.apn}（和当前一致）`
                        : `已备份原始 APN：${data.original.apn} · ${data.original.at}，点「还原原始 APN」可切回`;
                } else {
                    orig.hidden = true;
                }
            }
            if (!list.length) {
                select.innerHTML = '<option value="0">没有可用的 APN，点「重新读取」</option>';
                return;
            }
            select.innerHTML = list.map((a) => {
                const card = a.sub_name ? `[${a.sub_name}] ` : '';
                const label = `${card}${a.name || a.apn}${a.type ? ' · ' + a.type : ''}${a.current ? '（当前）' : ''}`;
                return `<option value="${a.id}"${a.current ? ' selected' : ''}>${esc(label)}</option>`;
            }).join('');
        } catch (err) {
            $('apn-note').textContent = err.message || '读取 APN 失败';
            if (!select.options.length) select.innerHTML = '<option value="0">读取失败，点「重新读取」</option>';
        }
    }

    async function saveAlerts() {
        const body = {
            enabled: $('alert-enabled').checked,
            warn: Number($('alert-warn').value) || 30,
            critical: Number($('alert-critical').value) || 15,
            emergency: Number($('alert-emergency').value) || 5,
            renotify_min: Number($('alert-renotify').value) || 15,
        };
        const button = $('btn-alert-save');
        button.disabled = true;
        try {
            const data = await api('/api/phone/alerts', { method: 'POST', body: JSON.stringify(body) });
            toast('ok', data.output || '已保存');
        } catch (err) {
            toast('err', err.message);
        } finally {
            button.disabled = false;
        }
    }

    async function testNotify() {
        const button = $('btn-alert-test');
        button.disabled = true;
        try {
            const data = await api('/api/phone/notify', { method: 'POST', body: '{}' });
            toast('ok', data.output || '已发送');
        } catch (err) {
            toast('err', err.message);
        } finally {
            button.disabled = false;
        }
    }

    function bandToText(band) {
        switch (String(band || '')) {
            case '2': return '2.4 GHz';
            case '5': return '5 GHz';
            case '6': return '6 GHz';
            default: return '';
        }
    }

    function renderSoftapSys(sys, cfg) {
        const el = $('sys-softap');
        if (!el) return;
        if (!sys) {
            el.className = 'dim';
            el.textContent = '系统实际：没读到 SoftApConfiguration（部分 ROM 的 dumpsys 格式不同）';
            return;
        }
        const parts = [];
        if (sys.ssid) parts.push(`SSID ${sys.ssid}`);
        if (sys.band) parts.push(sys.band);
        if (sys.security) parts.push(String(sys.security).toUpperCase());
        if (sys.channel) parts.push(`通道 ${sys.channel}`);
        if (sys.max_clients) parts.push(`上限 ${sys.max_clients} 台`);
        if (sys.hidden) parts.push('隐藏 SSID');
        if (sys.auto_shutdown && sys.shutdown_sec > 0) {
            parts.push(`闲置 ${Math.round(sys.shutdown_sec / 60)} 分钟自关`);
        }

        const diffs = [];
        if (!cfg.ssid && sys.ssid) {
            diffs.push('面板未设置 SSID');
        } else if (cfg.ssid && sys.ssid && String(cfg.ssid) !== String(sys.ssid)) {
            diffs.push('SSID');
        }
        const cfgBand = bandToText(cfg.band);
        if (cfgBand && sys.band && cfgBand !== sys.band) diffs.push('频段');
        if (cfg.security && sys.security) {
            const norm = (v) => String(v).toLowerCase().replace('wpa2/wpa3', 'wpa2');
            if (norm(cfg.security) !== norm(sys.security)) diffs.push('加密');
        }

        el.className = diffs.length ? 'dim warn-text' : 'dim';
        el.textContent = `系统实际：${parts.join(' · ')}` +
            (diffs.length ? `（与面板配置不一致：${diffs.join('、')}，保存一次才会写进系统）` : '');

        // 密码：默认掩码，点一下才显示明文（这是本机面板，密码本来就属于机主）
        if (sys.has_password && sys.pass) {
            const chip = document.createElement('span');
            chip.className = 'pw-chip';
            chip.textContent = ' · 密码 ●●●●●●';
            chip.title = '点击查看明文密码';
            chip.addEventListener('click', () => {
                if (chip.dataset.shown === '1') {
                    chip.textContent = ' · 密码 ●●●●●●';
                    chip.dataset.shown = '0';
                } else {
                    chip.textContent = ' · 密码 ' + sys.pass;
                    chip.dataset.shown = '1';
                }
            });
            el.appendChild(chip);
        } else if (sys.has_password) {
            el.appendChild(document.createTextNode(' · 有密码（系统侧没给明文）'));
        } else {
            el.appendChild(document.createTextNode(' · 无密码'));
        }
    }

    function renderAPNAttempts(attempts) {
        const box = $('apn-diag');
        if (!box || !attempts || !attempts.length) return;
        const lines = ['切换尝试：'];
        attempts.forEach((a, i) => {
            lines.push(`${i + 1}. ${a.strategy} → ${a.ok ? '成功' : '失败'}（退出码 ${a.code}）`);
            if (a.output) lines.push(`   ${a.output}`);
        });
        box.hidden = false;
        box.textContent = lines.join('\n');
    }

    async function diagAPN() {
        const button = $('btn-apn-diag');
        const box = $('apn-diag');
        button.disabled = true;
        try {
            const data = await api('/api/phone/apn/diag');
            const d = data.diag || {};
            const lines = [
                `root=${d.root ? '是' : '否'}  uid=${d.uid || '—'}`,
                `运营商数值=${d.numeric || '—'}  subId=${d.sub_id || 0}`,
                `preferapn：${d.prefer_raw || '（空）'}`,
                `settings preferred_apn = ${d.settings_value || '（空）'}`,
                `carriers：${d.carrier_count || 0} 条 ${d.carrier_err ? '（' + d.carrier_err + '）' : ''}`,
                `数据连接：${d.data_state || '—'}`,
            ];
            if (d.sim_info && d.sim_info.length) lines.push(`siminfo：${d.sim_info.join(' | ')}`);
            if (d.hints && d.hints.length) {
                lines.push('建议：');
                d.hints.forEach((h) => lines.push('· ' + h));
            }
            box.hidden = false;
            box.textContent = lines.join('\n');
        } catch (err) {
            box.hidden = false;
            box.textContent = '诊断失败：' + (err.message || '未知错误');
        } finally {
            button.disabled = false;
        }
    }

    async function switchAPN() {
        const id = Number($('apn-select').value);
        if (!id) {
            toast('err', '先选一条 APN');
            return;
        }
        const button = $('btn-apn-switch');
        button.disabled = true;
        try {
            const data = await api('/api/phone/apn', { method: 'POST', body: JSON.stringify({ id }) });
            toast('ok', data.output || '已切换');
            setTimeout(loadAPN, 1500);
        } catch (err) {
            toast('err', err.message);
            renderAPNAttempts(err.payload && err.payload.attempts);
        } finally {
            button.disabled = false;
        }
    }

    async function restoreAPN() {
        const button = $('btn-apn-restore');
        button.disabled = true;
        try {
            const data = await api('/api/phone/apn/restore', { method: 'POST', body: '{}' });
            toast('ok', data.output || '已还原');
            setTimeout(loadAPN, 1500);
        } catch (err) {
            toast('err', err.message);
            renderAPNAttempts(err.payload && err.payload.attempts);
        } finally {
            button.disabled = false;
        }
    }

    async function saveCharge() {
        const body = {
            enabled: $('charge-enabled').checked,
            stop_at: Number($('charge-stop').value) || 80,
            resume_at: Number($('charge-resume').value) || 75,
            min_interval_min: Number($('charge-interval').value) || 10,
        };
        const button = $('btn-charge-save');
        button.disabled = true;
        try {
            const data = await api('/api/phone/charge', { method: 'POST', body: JSON.stringify(body) });
            toast('ok', data.output || '已保存');
            phoneFormReady = false;
        } catch (err) {
            toast('err', err.message);
        } finally {
            button.disabled = false;
        }
    }

    // ------------------------------------------------------------ chime

    let chimeFormReady = false;

    function viaText(via) {
        switch (via) {
        case 'app': return 'App 播报';
        case 'tinyplay': return 'tinyplay';
        case 'stagefright': return 'stagefright';
        case 'notification': return '系统通知音';
        case 'mock': return '模拟（不会真响）';
        default: return '—';
        }
    }

    function renderChime(c) {
        if (!c) return;
        const cfg = c.config || {};

        if (!chimeFormReady) {
            $('chime-enabled').checked = cfg.enabled === true;
            $('chime-hour').checked = cfg.on_hour !== false;
            $('chime-half').checked = cfg.on_half === true;
            $('chime-tick').checked = cfg.tick !== false;
            $('chime-speak').checked = cfg.speak_time !== false;
            $('chime-boost').checked = cfg.boost_volume !== false;
            $('chime-quiet-from').value = cfg.quiet_from != null ? cfg.quiet_from : 23;
            $('chime-quiet-to').value = cfg.quiet_to != null ? cfg.quiet_to : 7;
            chimeFormReady = true;
        }

        const bits = [];
        if (!cfg.enabled) {
            bits.push('已关闭');
        } else {
            const rules = [];
            if (cfg.on_hour) rules.push('整点');
            if (cfg.on_half) rules.push('半点');
            bits.push(rules.join(' + '));
            if (c.last_at) bits.push(`上次 ${c.last_at.slice(11, 16)} · ${viaText(c.last_via)}`);
            if (c.next_at) bits.push(`下次 ${c.next_at.slice(11, 16)}`);
        }
        if (c.last_error) bits.push('上次失败：' + c.last_error);
        $('chime-note').textContent = bits.join(' · ') || '—';

        const rows = [];
        const row = (k, v) => rows.push(`<div class="kv-row"><span>${k}</span><b>${v}</b></div>`);
        if (c.app_installed) {
            row('面板 App', '在装，可滴答 + 朗读时间');
        } else {
            row('面板 App', '未安装，退到下一档');
        }
        row('命令行播放器', c.player ? esc(c.player) : '没有');
        row('最终兜底', '系统通知音（静音时不会响）');
        $('chime-kv').innerHTML = rows.join('');
        $('chime-wav').textContent = '素材：' + (c.wav_path || '—');
    }

    async function loadChime() {
        try {
            const data = await api('/api/sound');
            renderChime(data.chime);
        } catch (err) {
            $('chime-note').textContent = err.message || '读取报时状态失败';
        }
    }

    async function saveChime() {
        const body = {
            enabled: $('chime-enabled').checked,
            on_hour: $('chime-hour').checked,
            on_half: $('chime-half').checked,
            quiet_from: Number($('chime-quiet-from').value),
            quiet_to: Number($('chime-quiet-to').value),
            speak_time: $('chime-speak').checked,
            boost_volume: $('chime-boost').checked,
            tick: $('chime-tick').checked,
        };
        const button = $('btn-chime-save');
        button.disabled = true;
        try {
            const data = await api('/api/sound', { method: 'POST', body: JSON.stringify(body) });
            toast('ok', data.output || '已保存');
            chimeFormReady = false;
            setTimeout(loadChime, 400);
        } catch (err) {
            toast('err', err.message);
        } finally {
            button.disabled = false;
        }
    }

    async function testChime() {
        const button = $('btn-chime-test');
        button.disabled = true;
        try {
            const data = await api('/api/sound/test', { method: 'POST', body: '{}' });
            toast('ok', `${data.output || '已试听'}（通道：${viaText(data.via)}）`);
            setTimeout(loadChime, 500);
        } catch (err) {
            toast('err', err.message);
        } finally {
            button.disabled = false;
        }
    }

    async function speakCustom(wantVoice) {
        const input = $('speak-text');
        const text = (input.value || '').trim();
        if (!text) {
            toast('err', '先写一句要播的话');
            input.focus();
            return;
        }
        const button = wantVoice ? $('btn-speak') : $('btn-speak-tick');
        button.disabled = true;
        try {
            const data = await api('/api/sound/speak', {
                method: 'POST',
                body: JSON.stringify({ text, speak: wantVoice, tick: true, rate: 0.95 }),
            });
            toast(data.voice ? 'ok' : 'err', `${data.output || '已发送'}（通道：${viaText(data.via)}）`);
            $('speak-note').textContent = data.voice
                ? '上一条已用 App 的 TTS 念出来。'
                : `上一条没念出来，走的是「${viaText(data.via)}」。装上 App 才能朗读。`;
            setTimeout(loadChime, 500);
        } catch (err) {
            toast('err', err.message);
        } finally {
            button.disabled = false;
        }
    }

    // ------------------------------------------------------------ events

    // 路由器策略的按钮绑定：每个动作都是「改完立刻重新拉一次」，避免开关卡在旧值
    function bindRouter() {
        $('iso-toggle').addEventListener('change', async (e) => {
            const on = e.target.checked;
            const res = await post('/api/router/isolation', { enabled: on });
            toast(res.ok ? 'ok' : 'err', on ? '已开启客户端隔离' : '已关闭客户端隔离', res.error);
            if (!res.ok) e.target.checked = !on;
        });

        $('acl-seg').querySelectorAll('button').forEach((btn) => {
            btn.addEventListener('click', async () => {
                const mode = btn.dataset.acl;
                const list = (snap && snap.clients) || [];
                const auto = list.filter((c) => c.state === 'online').map((c) => c.mac);
                if (mode === 'white') {
                    const ok = confirm(`切到白名单会断开名单外的所有设备。\n\n当前在线 ${auto.length} 台会自动加进白名单，确定继续？`);
                    if (!ok) return;
                }
                const res = await post('/api/router/acl', { mode, auto_macs: mode === 'white' ? auto : [] });
                toast(res.ok ? 'ok' : 'err', res.ok ? '访问模式已切换' : '切换失败', res.error);
            });
        });

        $('btn-allow-current').addEventListener('click', async () => {
            const list = (snap && snap.clients) || [];
            const online = list.filter((c) => c.state === 'online');
            if (!online.length) {
                toast('warn', '当前没有在线设备');
                return;
            }
            let done = 0;
            for (const c of online) {
                const res = await post('/api/router/allow', { mac: c.mac, allowed: true });
                if (res.ok) done += 1;
            }
            toast('ok', `${done} 台设备已加入白名单`);
        });

        $('join-notify').addEventListener('change', async (e) => {
            const res = await post('/api/router/notify', { enabled: e.target.checked });
            toast(res.ok ? 'ok' : 'err', '新设备通知已更新', res.error);
        });

        $('btn-fwd-add').addEventListener('click', async () => {
            const port = Number($('fwd-port').value);
            const toPort = Number($('fwd-toport').value) || port;
            const body = {
                action: 'add',
                proto: $('fwd-proto').value,
                port,
                to_ip: $('fwd-ip').value.trim(),
                to_port: toPort,
                note: $('fwd-note-in').value.trim(),
            };
            if (!port) {
                toast('warn', '先填外网端口');
                return;
            }
            const res = await post('/api/router/forward', body);
            if (res.ok) {
                $('fwd-port').value = '';
                $('fwd-ip').value = '';
                $('fwd-toport').value = '';
                $('fwd-note-in').value = '';
            }
            toast(res.ok ? 'ok' : 'err', res.ok ? '转发已添加' : '添加失败', res.error);
        });

        $('fwd-list').addEventListener('click', async (e) => {
            const btn = e.target.closest('[data-del]');
            if (!btn) return;
            const res = await post('/api/router/forward', {
                action: 'remove', proto: btn.dataset.proto, port: Number(btn.dataset.del),
            });
            toast(res.ok ? 'ok' : 'err', res.ok ? '转发已删除' : '删除失败', res.error);
        });

        $('btn-dns-save').addEventListener('click', async () => {
            const res = await post('/api/router/dns', {
                enabled: $('dns-toggle').checked,
                server: $('dns-server').value.trim(),
            });
            toast(res.ok ? 'ok' : 'err', res.ok ? 'DNS 策略已保存' : '保存失败', res.error);
        });

        $('btn-sch-add').addEventListener('click', async () => {
            const mac = $('sch-mac').value;
            if (!mac) {
                toast('warn', '先连一台设备再来加时段');
                return;
            }
            const res = await post('/api/router/schedule', {
                action: 'add',
                mac,
                from: $('sch-from').value,
                to: $('sch-to').value,
                days: $('sch-days').value.split(',').map(Number),
                enabled: true,
            });
            toast(res.ok ? 'ok' : 'err', res.ok ? '时段已添加' : '添加失败', res.error);
            if (res.ok) loadEvents();
        });

        $('btn-sch-clear').addEventListener('click', async () => {
            if (!confirm('清空所有时段规则？')) return;
            const res = await post('/api/router/schedule', { action: 'remove', mac: '' });
            toast(res.ok ? 'ok' : 'err', '时段已清空', res.error);
            if (res.ok) loadEvents();
        });

        $('sch-list').addEventListener('click', async (e) => {
            const row = e.target.closest('.sch-row');
            if (!row) return;
            const base = { mac: row.dataset.mac, from: row.dataset.from, to: row.dataset.to };
            if (e.target.dataset.schDel) {
                const res = await post('/api/router/schedule', Object.assign({ action: 'remove' }, base));
                toast(res.ok ? 'ok' : 'err', '时段已删除', res.error);
            } else if (e.target.dataset.schToggle) {
                const res = await post('/api/router/schedule', Object.assign({
                    action: 'toggle', enabled: e.target.dataset.schToggle === '1',
                }, base));
                toast(res.ok ? 'ok' : 'err', '时段已切换', res.error);
            } else {
                return;
            }
            loadEvents();
        });

        $('btn-flow-reset').addEventListener('click', async () => {
            if (!confirm('清空后会从 0 重新累计今日与历史流量，确定？')) return;
            const res = await post('/api/router/traffic', { mac: '' });
            toast(res.ok ? 'ok' : 'err', '流量账已清零', res.error);
        });

        loadEvents();
        setInterval(loadEvents, 30000);
    }

    function bind() {
        $('login-btn').addEventListener('click', doLogin);
        $('login-input').addEventListener('keydown', (event) => {
            if (event.key === 'Enter') doLogin();
        });

        $('btn-logout').addEventListener('click', async () => {
            try {
                await fetch('/api/logout', { method: 'POST', credentials: 'same-origin' });
            } catch (err) { /* 忽略 */ }
            showLogin();
        });

        $('btn-restart-svc').addEventListener('click', restartPanel);
        $('btn-alert-save').addEventListener('click', saveAlerts);
        $('btn-alert-test').addEventListener('click', testNotify);
        $('btn-apn-switch').addEventListener('click', switchAPN);
        $('btn-apn-restore').addEventListener('click', restoreAPN);
        $('btn-apn-refresh').addEventListener('click', loadAPN);
        $('btn-apn-diag').addEventListener('click', diagAPN);
        $('btn-deep-load').addEventListener('click', () => loadDeep(false));
        bindRouter();
        bindScene();
        bindPower();
        bindScreen();
        bindNotify();
        $('btn-deep-refresh').addEventListener('click', () => loadDeep(true));
        $('btn-charge-save').addEventListener('click', saveCharge);
        $('btn-temp-save').addEventListener('click', saveTempGuard);
        $('btn-smart-save').addEventListener('click', saveSmart);
        $('btn-chime-save').addEventListener('click', saveChime);
        $('btn-chime-test').addEventListener('click', testChime);
        $('btn-speak').addEventListener('click', () => speakCustom(true));
        $('btn-speak-tick').addEventListener('click', () => speakCustom(false));
        $('speak-text').addEventListener('keydown', (e) => {
            if (e.key === 'Enter') {
                e.preventDefault();
                speakCustom(true);
            }
        });
        $('btn-restart-panel').addEventListener('click', restartPanel);
        $('btn-view-log').addEventListener('click', loadLog);
        $('btn-diag').addEventListener('click', () => {
            window.location.href = '/api/diag';
        });
        $('btn-csv').addEventListener('click', () => {
            window.location.href = '/api/export/clients.csv';
        });
        $('log-close').addEventListener('click', () => $('log-modal').classList.add('hidden'));
        $('log-search').addEventListener('click', fetchLog);
        $('log-q').addEventListener('keydown', (e) => {
            if (e.key === 'Enter') fetchLog();
        });
        $('log-level').addEventListener('change', () => {
            if (!$('log-modal').classList.contains('hidden')) fetchLog();
        });

        // 截图（MJPEG）画质三档
        $('frame-quality').addEventListener('click', async (e) => {
            const btn = e.target.closest('button');
            if (!btn || btn.disabled) return;
            try {
                const r = await postMust('/api/screen/quality', { level: btn.dataset.q });
                toast('', r.output || '画质已切换');
                await loadScreen();
                if (!screenUI.live) {
                    $('screen-frame').src = `/api/screen/frame?ts=${Date.now()}`;
                }
            } catch (err) {
                toast('err', err.message);
            }
        });

        // 配置导出 / 导入
        $('btn-config-export').addEventListener('click', () => {
            window.location.href = '/api/config/export';
        });
        $('btn-config-import').addEventListener('click', () => $('config-file').click());
        $('config-file').addEventListener('change', async (e) => {
            const file = e.target.files && e.target.files[0];
            e.target.value = '';
            if (!file) return;
            if (!window.confirm(`导入「${file.name}」会覆盖同名配置项（热点参数、白名单、场景规则、推送通道等），继续吗？`)) return;
            try {
                const text = await file.text();
                let parsed;
                try {
                    parsed = JSON.parse(text);
                } catch (err) {
                    throw new Error('这不是合法的 JSON 文件');
                }
                const r = await postMust('/api/config/import', parsed);
                toast('', r.output || '配置已导入');
                setTimeout(() => window.location.reload(), 1200);
            } catch (err) {
                toast('err', '导入失败：' + err.message);
            }
        });

        $('btn-copy-password').addEventListener('click', async () => {
            const value = $('in-panel-password').value;
            try {
                await navigator.clipboard.writeText(value);
                toast('', '口令已复制');
            } catch (err) {
                $('in-panel-password').select();
                toast('warn', '浏览器不允许自动复制，已选中文本，请手动复制');
            }
        });

        bindSelfTest();

        $('auto-seg').addEventListener('click', (event) => {
            const button = event.target.closest('button');
            if (!button) return;
            saveModule({ auto_start: button.dataset.auto === '1' });
        });

        $('in-poll').addEventListener('change', () => {
            saveModule({ poll_seconds: Number($('in-poll').value) });
        });

        $('hotspot-toggle').addEventListener('change', (event) => {
            const on = event.target.checked;
            const cfg = (snap && snap.config) || {};
            if (on) {
                runAction('开启热点', () => api('/api/hotspot/start', {
                    method: 'POST',
                    body: JSON.stringify({
                        ssid: cfg.ssid || 'AndroidAP',
                        security: cfg.security || 'wpa2',
                        password: '',
                        band: cfg.band || '2',
                    }),
                }));
            } else {
                runAction('关闭热点', () => api('/api/hotspot/stop', { method: 'POST' }));
            }
        });

        $('band-seg').addEventListener('click', (event) => {
            const button = event.target.closest('button');
            if (!button || button.disabled) return;
            selectedBand = button.dataset.band;
            Array.from($('band-seg').children).forEach((el) => {
                el.classList.toggle('on', el === button);
            });
        });

        $('in-security').addEventListener('change', () => {
            $('pass-field').style.display = $('in-security').value === 'open' ? 'none' : '';
        });

        $('btn-apply').addEventListener('click', applyHotspot);
        $('btn-restart').addEventListener('click', () => {
            runAction('重启热点', () => api('/api/hotspot/restart', { method: 'POST' }));
        });
        $('btn-stop').addEventListener('click', () => {
            runAction('关闭热点', () => api('/api/hotspot/stop', { method: 'POST' }));
        });

        $('client-list').addEventListener('click', (event) => {
            const button = event.target.closest('.more');
            if (button) openModal(button.dataset.mac);
        });

        $('m-close').addEventListener('click', closeModal);
        $('modal').addEventListener('click', (event) => {
            if (event.target === $('modal')) closeModal();
        });
        $('log-modal').addEventListener('click', (event) => {
            if (event.target === $('log-modal')) $('log-modal').classList.add('hidden');
        });
        document.addEventListener('keydown', (event) => {
            if (event.key === 'Escape') {
                closeModal();
                $('log-modal').classList.add('hidden');
            }
        });

        $('m-name-save').addEventListener('click', () => {
            if (!modalMac) return;
            const mac = modalMac;
            const name = $('m-name').value.trim();
            runAction(name ? '保存备注' : '清除备注', () => api(`/api/clients/${mac}/name`, {
                method: 'POST',
                body: JSON.stringify({ name }),
            }));
        });

        $('btn-global-limit').addEventListener('click', () => {
            const down = Number($('gl-down').value || 0);
            const up = Number($('gl-up').value || 0);
            if (down < 0 || up < 0) {
                toast('err', '限速值不能为负');
                return;
            }
            const label = (down || up) ? `全部设备限速 ↓${down || 0}k ↑${up || 0}k` : '取消全部限速';
            runAction(label, () => api('/api/clients/all/limit', {
                method: 'POST',
                body: JSON.stringify({ down_kbps: down, up_kbps: up }),
            }));
        });

        $('btn-autostop').addEventListener('click', () => {
            const minutes = Number($('autostop-min').value || 0);
            if (!minutes) {
                toast('err', '请输入分钟数');
                return;
            }
            runAction(`${minutes} 分钟后关闭热点`, () => api('/api/hotspot/auto-stop', {
                method: 'POST',
                body: JSON.stringify({ minutes }),
            }));
        });

        $('btn-autostop-cancel').addEventListener('click', () => {
            $('autostop-min').value = '';
            runAction('取消定时关闭', () => api('/api/hotspot/auto-stop', {
                method: 'POST',
                body: JSON.stringify({ minutes: 0 }),
            }));
        });

        $('m-limit-apply').addEventListener('click', () => {
            const down = Number($('m-limit-down').value || 0);
            const up = Number($('m-limit-up').value || 0);
            if (down < 0 || up < 0) {
                toast('err', '限速值不能为负');
                return;
            }
            const label = (down || up) ? `限速 ↓${down || 0}k ↑${up || 0}k` : '取消限速';
            runAction(label, () => api(`/api/clients/${modalMac}/limit`, {
                method: 'POST',
                body: JSON.stringify({ down_kbps: down, up_kbps: up }),
            }));
        });

        $('m-kick').addEventListener('click', () => {
            if (!modalMac) return;
            const mac = modalMac;
            closeModal();
            runAction('断开设备', () => api(`/api/clients/${mac}/kick`, { method: 'POST' }));
        });

        $('m-block').addEventListener('click', () => {
            if (!modalMac) return;
            const mac = modalMac;
            const client = ((snap && snap.clients) || []).find((c) => c.mac === mac);
            const next = !(client && client.blocked);
            closeModal();
            runAction(next ? '封禁设备' : '解除封禁', () => api(`/api/clients/${mac}/block`, {
                method: 'POST',
                body: JSON.stringify({ blocked: next }),
            }));
        });

        window.addEventListener('resize', () => drawChart());
    }

    // ---------------------------------------------------------- 深度诊断
    // 一次十几个 dumpsys，慢，所以按需加载，展开才请求，结果后端缓存 15 秒。

    let deepLoaded = false;

    function dRow(k, v, cls) {
        if (v == null || v === '') return '';
        const c = cls ? ` ${cls}` : '';
        return `<div class="deep-row"><span class="k">${esc(k)}</span><span class="v${c}">${esc(v)}</span></div>`;
    }

    function dRowHTML(k, html) {
        if (!html) return '';
        return `<div class="deep-row"><span class="k">${esc(k)}</span><span class="v">${html}</span></div>`;
    }

    function dGroup(title, rows, opts) {
        const o = opts || {};
        const body = rows.filter(Boolean).join('');
        const hint = o.hint ? `<div class="deep-hint">${esc(o.hint)}</div>` : '';
        const tag = o.tag ? `<span class="dim">${esc(o.tag)}</span>` : '';
        return `<div class="deep-group${o.wide ? ' wide' : ''}">`
            + `<div class="deep-group-title"><span>${esc(title)}</span>${tag}</div>`
            + `<div class="deep-rows">${body || dRow('状态', '没有读到数据')}</div>`
            + hint
            + '</div>';
    }

    function renderDeep(d) {
        const box = $('deep-groups');
        const parts = [];

        if (d.audio) {
            const a = d.audio;
            const rows = [];
            if (a.volume != null && a.max != null) {
                const pct = a.max > 0 ? Math.round((a.volume / a.max) * 100) : 0;
                rows.push(dRowHTML('媒体音量',
                    `${esc(a.volume)}/${esc(a.max)}（${pct}%）`
                    + `<div class="deep-bar"><i style="width:${pct}%"></i></div>`));
                if (a.volume === 0) rows[rows.length - 1] = dRow('媒体音量', `${a.volume}/${a.max}（0%，不会响）`, 'deep-bad');
            }
            rows.push(dRow('是否静音', a.muted ? '是' : '否', a.muted ? 'deep-bad' : 'deep-good'));
            if (a.zen_mode != null) {
                rows.push(dRow('勿扰模式', `${a.zen_text}（${a.zen_mode}）`, a.zen_mode >= 2 ? 'deep-bad' : ''));
            }
            rows.push(dRow('铃声模式', a.ringer_mode));
            parts.push(dGroup('发声通道', rows, { hint: a.hint, tag: '报时听不见看这里' }));
        }

        if (d.dns) {
            const n = d.dns;
            const rows = [];
            const modeText = { off: '关闭', opportunistic: '自动（有机会就用 DoT）', hostname: '指定主机名（DoT）' };
            rows.push(dRow('私有 DNS', modeText[n.private_mode] || n.private_mode || '—',
                n.private_mode === 'hostname' ? 'deep-bad' : ''));
            if (n.private_host) rows.push(dRow('DNS 主机', n.private_host));
            rows.push(dRow('解析服务器', (n.servers && n.servers.length) ? n.servers.join('、') : '没读到'));
            rows.push(dRow('默认网络', n.default_net));
            parts.push(dGroup('DNS', rows, { hint: n.hint, tag: '能连不能上网' }));
        }

        if (d.route) {
            const r = d.route;
            const rows = [];
            rows.push(dRow('默认出口', r.default_iface || '—'));
            rows.push(dRow('网关', r.gateway));
            rows.push(dRow('VPN 在链路', r.vpn_present ? '是' : '否', r.vpn_present ? 'deep-bad' : 'deep-good'));
            const ifaces = (r.entries || []).map((e) => {
                const flags = [];
                if (e.default) flags.push('默认');
                if (e.vpn) flags.push('VPN');
                const ip = e.ip ? `${e.ip}/${e.prefix || '?'}` : '无地址';
                const mtu = e.mtu != null ? ` MTU ${e.mtu}` : '';
                return dRow(e.iface, `${ip}${mtu}${flags.length ? ' · ' + flags.join('/') : ''}`);
            });
            parts.push(dGroup('路由与 MTU', rows.concat(ifaces), { hint: r.hint, wide: false }));
        }

        if (d.traffic) {
            const t = d.traffic;
            if (t.available && t.top && t.top.length) {
                const rows = t.top.slice(0, 8).map((u) => dRow(
                    'UID ' + u.uid,
                    `收 ${bytes(u.rx_byte)} · 发 ${bytes(u.tx_byte)}`,
                ));
                parts.push(dGroup('热点流量 Top', rows, { hint: t.hint, tag: '按 uid 排序' }));
            } else {
                parts.push(dGroup('热点流量 Top', [dRow('状态', t.hint || '没有数据')]));
            }
        }

        if (d.policy) {
            const p = d.policy;
            const rows = [];
            if (p.restrict_background != null) {
                rows.push(dRow('后台数据限制', p.restrict_background ? '已开启' : '关闭', p.restrict_background ? 'deep-bad' : 'deep-good'));
            }
            if (p.low_power != null) {
                rows.push(dRow('省电模式', p.low_power ? '开启' : '关闭', p.low_power ? 'deep-bad' : 'deep-good'));
            }
            parts.push(dGroup('后台限制', rows, { hint: p.hint }));
        }

        if (d.wifi_link) {
            const w = d.wifi_link;
            const rows = [
                dRow('上游 SSID', w.ssid),
                dRow('BSSID', w.bssid),
                dRow('WiFi 标准', w.standard),
                dRow('信号', w.rssi != null ? `${w.rssi} dBm` : ''),
                dRow('链路速率', w.link_mbps != null ? `${w.link_mbps} Mbps` : ''),
                dRow('发送速率', w.tx_mbps != null ? `${w.tx_mbps} Mbps` : ''),
                dRow('频点/信道', w.freq_mhz != null ? `${w.freq_mhz} MHz · 信道 ${w.channel || '?'}` : ''),
            ];
            parts.push(dGroup('WiFi 中继链路', rows, { hint: w.hint }));
        }

        if (d.thermal) {
            const th = d.thermal;
            const rows = [];
            if (th.status != null) {
                rows.push(dRow('节流等级', `${th.status_text}（${th.status}）`, th.status >= 2 ? 'deep-bad' : 'deep-good'));
            }
            (th.zones || []).slice(0, 14).forEach((z) => {
                rows.push(dRow(z.name || '分区', `${z.value.toFixed(1)} °C`, z.value >= 45 ? 'deep-bad' : ''));
            });
            const srcTag = th.source === 'sysfs' ? '取自 sysfs'
                : th.source === 'thermalservice' ? '取自 thermalservice' : '同类传感器已合并';
            parts.push(dGroup('分区温度', rows, { hint: th.hint, tag: srcTag }));
        }

        if (d.battery) {
            const b = d.battery;
            const rows = [
                dRow('健康', b.health),
                dRow('材质', b.technology),
                dRow('电压', b.voltage_mv != null ? `${b.voltage_mv} mV` : ''),
                dRow('库仑计', b.charge_counter_uah != null ? `${b.charge_counter_uah} µAh` : ''),
                dRow('循环次数', b.cycle_count != null ? `${b.cycle_count} 次` : ''),
                dRow('当前电量', b.capacity != null ? `${b.capacity}%` : ''),
            ];
            parts.push(dGroup('电池健康', rows, { hint: b.hint }));
        }

        if (d.cell) {
            const c = d.cell;
            const rows = [
                dRow('网络类型', c.network_type),
                dRow('运营商', c.operator),
                dRow('5G 状态', c.nr_state),
                dRow('小区 ID', c.ci != null ? String(c.ci) : ''),
                dRow('PCI', c.pci),
                dRow('TAC', c.tac),
                dRow('EARFCN', c.earfcn),
                dRow('频段', c.band),
                dRow('SS-RSRP', c.ss_rsrp != null ? `${c.ss_rsrp} dBm` : ''),
                dRow('SS-SINR', c.ss_sinr != null ? `${c.ss_sinr} dB` : ''),
                dRow('漫游', c.roaming == null ? '' : (c.roaming ? '是' : '否')),
            ];
            parts.push(dGroup('小区与 5G', rows, { hint: c.hint, tag: '信号满格但慢就看这里' }));
        }

        if (d.cpu_freq) {
            const f = d.cpu_freq;
            const rows = [
                dRow('调频器', f.governor),
                dRow('在线核', `${f.online_n}/${f.total_n}`, f.online_n < f.total_n ? 'deep-bad' : 'deep-good'),
            ];
            (f.cores || []).slice(0, 8).forEach((c) => {
                if (!c.online) return;
                const ghz = (c.cur_khz / 1000000).toFixed(2);
                const maxGhz = c.max_khz ? (c.max_khz / 1000000).toFixed(2) : '?';
                rows.push(dRow('CPU' + c.cpu, `${ghz} / ${maxGhz} GHz`));
            });
            parts.push(dGroup('CPU 调频', rows, { hint: f.hint }));
        }

        if (d.mem) {
            const m = d.mem;
            const rows = [];
            if (m.used_pct != null) {
                rows.push(dRowHTML('真实占用',
                    `${m.used_pct}%<div class="deep-bar"><i style="width:${m.used_pct}%"></i></div>`));
            }
            rows.push(dRow('总计', m.total_kb != null ? bytes(m.total_kb * 1024) : ''));
            rows.push(dRow('可用', m.available_kb != null ? bytes(m.available_kb * 1024) : ''));
            rows.push(dRow('空闲', m.free_kb != null ? bytes(m.free_kb * 1024) : ''));
            if (m.swap_total_kb) rows.push(dRow('Swap 已用', bytes((m.swap_total_kb - (m.swap_free_kb || 0)) * 1024)));
            parts.push(dGroup('内存压力', rows, { hint: m.hint, tag: '按 MemAvailable 算' }));
        }

        if (d.power) {
            const p = d.power;
            const rows = [
                dRow('屏幕', p.screen_on == null ? '' : (p.screen_on ? '亮' : '灭'), p.screen_on ? '' : ''),
                dRow('唤醒状态', p.wakefulness),
                dRow('刷新率', p.refresh_hz != null ? `${p.refresh_hz} Hz` : ''),
                dRow('亮度', p.brightness),
                dRow('勿扰', p.zen_mode),
            ];
            parts.push(dGroup('屏幕与电源', rows, { hint: p.hint }));
        }

        if (d.root) {
            const r = d.root;
            const rows = [
                dRow('Root 方案', r.manager || '未知'),
                dRow('版本', r.version),
                dRow('SELinux', r.selinux, r.selinux === 'Permissive' ? 'deep-bad' : 'deep-good'),
                dRow('su 路径', r.su_path),
                dRow('当前 uid=0', r.uid_zero == null ? '' : (r.uid_zero ? '是' : '否'), r.uid_zero ? 'deep-good' : 'deep-bad'),
            ];
            parts.push(dGroup('Root 与 SELinux', rows, { hint: r.hint, tag: '命令不生效先看这里' }));
        }

        if (d.build) {
            const b = d.build;
            const rows = [
                dRow('机型', b.model),
                dRow('SDK', b.sdk),
                dRow('安全补丁', b.security_patch),
                dRow('BL 验证', b.verified_boot),
                dRow('BL 锁定', b.flash_locked === '1' ? '已锁' : (b.flash_locked === '0' ? '已解锁' : b.flash_locked)),
                dRow('指纹', b.fingerprint),
            ];
            parts.push(dGroup('系统与安全', rows, { hint: b.hint }));
        }

        if (d.packages) {
            const p = d.packages;
            const rows = [
                dRow('三方应用', p.third_party_count != null ? `${p.third_party_count} 个` : ''),
                dRow('面板 App', p.panel_installed == null ? '' : (p.panel_installed ? '已安装' : '未安装'),
                    p.panel_installed ? 'deep-good' : 'deep-bad'),
                dRow('面板 targetSdk', p.panel_target_sdk),
                dRow('示例', (p.sample || []).join('、')),
            ];
            parts.push(dGroup('应用', rows, { hint: p.hint }));
        }

        if (d.errors && d.errors.length) {
            parts.push(`<div class="deep-err">采集失败：\n${esc(d.errors.join('\n'))}</div>`);
        }

        box.innerHTML = parts.join('');
    }

    async function loadDeep(force) {
        const btn = $('btn-deep-load');
        const body = $('deep-body');
        const note = $('deep-note');
        const refresh = $('btn-deep-refresh');

        if (deepLoaded && !force) {
            body.hidden = !body.hidden;
            btn.textContent = body.hidden ? '展开' : '收起';
            if (refresh) refresh.hidden = body.hidden;
            return;
        }

        btn.disabled = true;
        const old = btn.textContent;
        btn.textContent = '读取中…';
        note.textContent = '正在跑 dumpsys，大约 2~4 秒…';
        try {
            const data = await api('/api/phone/deep' + (force ? '?force=1' : ''));
            const deep = data.deep || {};
            renderDeep(deep);
            deepLoaded = true;
            body.hidden = false;
            btn.textContent = '收起';
            if (refresh) refresh.hidden = false;
            const cost = deep.cost_ms != null ? `，耗时 ${deep.cost_ms} ms` : '';
            const errs = (deep.errors && deep.errors.length) ? `，${deep.errors.length} 项没读到` : '';
            note.textContent = `采集于 ${deep.at || '—'}${cost}${errs}`;
        } catch (err) {
            note.textContent = '读取失败：' + (err.message || '未知错误');
            btn.textContent = old === '读取中…' ? '重试' : old;
        } finally {
            btn.disabled = false;
        }
    }

    // ------------------------------------------------------------ 推送通道

    const notifyState = { channels: [], types: [] };

    // 每种通道要填哪几个格子，统一成一张表，加通道只需要在这里加一行。
    const NOTIFY_FIELDS = {
        system: [],
        ntfy: [
            { f: 'url', label: '服务器', ph: '留空即 ntfy.sh' },
            { f: 'topic', label: '主题' },
            { f: 'token', label: '访问令牌（可选）' },
        ],
        bark: [
            { f: 'url', label: '服务器', ph: '留空即 api.day.app' },
            { f: 'token', label: '设备 key' },
        ],
        serverchan: [{ f: 'token', label: 'SendKey' }],
        telegram: [
            { f: 'token', label: 'bot token' },
            { f: 'chat_id', label: 'chat_id' },
        ],
        wecom: [{ f: 'url', label: '群机器人 webhook 完整地址' }],
        gotify: [
            { f: 'url', label: '服务器地址', ph: 'https://gotify.example.com' },
            { f: 'token', label: '应用 token' },
        ],
        dingtalk: [
            { f: 'url', label: '群机器人 webhook' },
            { f: 'token', label: '加签 secret（可选）' },
        ],
        feishu: [
            { f: 'url', label: '群机器人 webhook' },
            { f: 'token', label: '签名密钥（可选）' },
        ],
        pushplus: [
            { f: 'token', label: 'token' },
            { f: 'url', label: '服务器（可选）', ph: '留空即官方' },
        ],
        wxpusher: [
            { f: 'token', label: 'appToken' },
            { f: 'chat_id', label: 'UID（可选，逗号分隔）' },
        ],
        pushdeer: [
            { f: 'token', label: 'pushkey' },
            { f: 'url', label: '服务器（可选）', ph: '留空即 api2.pushdeer.com' },
        ],
        discord: [{ f: 'url', label: '频道 webhook 地址' }],
        slack: [{ f: 'url', label: '频道 webhook 地址' }],
        pushover: [
            { f: 'token', label: '应用 token' },
            { f: 'chat_id', label: '用户 key' },
        ],
        webhook: [
            { f: 'url', label: '接收端地址' },
            { f: 'token', label: '令牌（可选）' },
        ],
    };

    async function loadNotify() {
        try {
            const data = await api('/api/notify/channels');
            notifyState.channels = data.channels || [];
            notifyState.types = data.types || [];
            renderNotify();
        } catch (err) {
            $('notify-result').textContent = '读取通道失败：' + err.message;
        }
    }

    function notifyTypeInfo(type) {
        return notifyState.types.find((t) => t.type === type) || { name: type, hint: '' };
    }

    function renderNotify() {
        const list = $('notify-list');
        const addSel = $('notify-add-type');
        if (!addSel.options.length) {
            notifyState.types.forEach((t) => {
                const option = document.createElement('option');
                option.value = t.type;
                option.textContent = t.name;
                addSel.appendChild(option);
            });
        }
        list.innerHTML = '';
        if (!notifyState.channels.length) {
            list.innerHTML = '<div class="dim">还没有通道，先加一条「手机通知栏」</div>';
            return;
        }
        notifyState.channels.forEach((ch, i) => {
            const info = notifyTypeInfo(ch.type);
            const fields = (NOTIFY_FIELDS[ch.type] || []).map((spec) => {
                const val = esc(ch[spec.f] || '');
                const ph = esc(spec.ph || '');
                const cls = spec.f === 'topic' || spec.f === 'chat_id' || spec.ph ? 'field' : 'field grow';
                return `<div class="${cls}"><label>${esc(spec.label)}</label><input data-f="${spec.f}" value="${val}" placeholder="${ph}"></div>`;
            });
            const row = document.createElement('div');
            row.className = 'notify-row';
            row.innerHTML = `
                <div class="notify-row-head">
                    <label class="check-row"><input type="checkbox" data-f="enabled" ${ch.enabled ? 'checked' : ''}><span>${esc(info.name)}</span></label>
                    <span class="dim grow">${esc(info.hint || '')}</span>
                    <button class="btn small" data-act="del">删除</button>
                </div>
                <div class="row">${fields.join('')}</div>`;
            row.querySelector('[data-act="del"]').addEventListener('click', () => {
                collectNotify();
                notifyState.channels.splice(i, 1);
                renderNotify();
            });
            list.appendChild(row);
        });
    }

    // 把界面上正在编辑的值收回内存，避免保存前切走丢改动。
    function collectNotify() {
        const rows = $('notify-list').querySelectorAll('.notify-row');
        rows.forEach((row, i) => {
            const ch = notifyState.channels[i];
            if (!ch) return;
            row.querySelectorAll('[data-f]').forEach((el) => {
                const field = el.dataset.f;
                if (field === 'enabled') {
                    ch.enabled = el.checked;
                } else {
                    ch[field] = el.value.trim();
                }
            });
        });
        return notifyState.channels;
    }

    async function saveNotify() {
        const channels = collectNotify();
        const res = await post('/api/notify/channels', { channels });
        if (!res.ok) {
            toast('err', res.error);
            return;
        }
        notifyState.channels = res.data.channels || [];
        renderNotify();
        toast('ok', res.data.output || '已保存');
    }

    async function testNotifyChannels() {
        collectNotify();
        const button = $('btn-notify-test');
        button.disabled = true;
        try {
            const data = await api('/api/notify/test', { method: 'POST', body: '{}' });
            const lines = (data.results || []).map((r) => `${r.ok ? '✓' : '✗'} ${r.label}${r.ok ? '' : '：' + r.error}`);
            $('notify-result').textContent = lines.join('\n') || data.output || '—';
            toast(lines.some((line) => line.startsWith('✗')) ? 'err' : 'ok', data.output || '测试完成');
        } catch (err) {
            $('notify-result').textContent = '测试失败：' + err.message;
            toast('err', err.message);
        } finally {
            button.disabled = false;
        }
    }

    function bindNotify() {
        $('btn-notify-add').addEventListener('click', () => {
            collectNotify();
            if (notifyState.channels.length >= 8) {
                toast('err', '最多 8 条通道');
                return;
            }
            notifyState.channels.push({ type: $('notify-add-type').value, enabled: true, url: '', token: '', topic: '', chat_id: '' });
            renderNotify();
        });
        $('btn-notify-save').addEventListener('click', saveNotify);
        $('btn-notify-test').addEventListener('click', testNotifyChannels);
    }

    // ------------------------------------------------------------ 屏幕画面

    const screenUI = { info: null, live: false, touched: false };

    // 视频投屏状态。on=true 表示当前是 H.264/MSE 模式（否则跑 MJPEG）。
    const screenVideo = {
        on: false, codec: '', fps: 0, err: '', stopByUser: false,
        abort: null, reader: null, ms: null, sb: null, objURL: '', queue: [], relink: 0, pumpTimer: null
    };

    // HTTP 分块传输会把一个 moof 拦腰切断，而 appendBuffer 只吃完整 box，
    // 边界错一次整条流就报错停摆。所以服务端虽然按「一帧一次 Write」发，
    // 前端还是得按 box 长度自己重新对齐。
    function makeBoxSplitter() {
        let buf = new Uint8Array(0);
        return {
            push(chunk) {
                const nb = new Uint8Array(buf.length + chunk.length);
                nb.set(buf, 0);
                nb.set(chunk, buf.length);
                buf = nb;
                const out = [];
                let off = 0;
                while (buf.length - off >= 8) {
                    const dv = new DataView(buf.buffer, buf.byteOffset + off, 8);
                    const size = dv.getUint32(0);
                    const type = String.fromCharCode(buf[off + 4], buf[off + 5], buf[off + 6], buf[off + 7]);
                    if (size < 8) { off = buf.length; break; }   // 脏数据，整段丢掉重新对齐
                    if (buf.length - off < size) break;           // 还没收全
                    out.push({ type: type, data: buf.subarray(off, off + size) });
                    off += size;
                }
                if (off > 0) buf = buf.subarray(off);
                return out;
            },
            reset() { buf = new Uint8Array(0); }
        };
    }

    function screenVideoStop() {
        screenVideo.stopByUser = true;
        if (screenVideo.abort) { try { screenVideo.abort.abort(); } catch (e) { } screenVideo.abort = null; }
        if (screenVideo.reader) { try { screenVideo.reader.cancel(); } catch (e) { } screenVideo.reader = null; }
        if (screenVideo.ms && screenVideo.ms.readyState === 'open' && screenVideo.sb && !screenVideo.sb.updating) {
            try { screenVideo.ms.endOfStream(); } catch (e) { }
        }
        screenVideo.ms = null;
        screenVideo.sb = null;
        screenVideo.queue = [];
        if (screenVideo.pumpTimer) { clearInterval(screenVideo.pumpTimer); screenVideo.pumpTimer = null; }
        screenVideo.on = false;
        const video = $('screen-video');
        if (video) {
            try { video.pause(); } catch (e) { }
            video.removeAttribute('src');
            try { video.load(); } catch (e) { }
        }
        if (screenVideo.objURL) {
            try { URL.revokeObjectURL(screenVideo.objURL); } catch (e) { }
            screenVideo.objURL = '';
        }
        const stage = $('screen-stage');
        if (stage) stage.classList.remove('video');
    }

    // 起一路 H.264 流：fetch → 拆 box → MediaSource → <video>。
    // 任何一步不行都抛错，由调用方退回 MJPEG。
    // wake=true 只在用户亲手点「实时画面」时传：服务端会用 KEYCODE_WAKEUP
    // 把屏幕点亮（不动锁屏）。自动重连一律不传，不能替用户决定亮屏。
    async function screenVideoStart(wake) {
        screenVideoStop();
        screenVideo.stopByUser = false;
        screenVideo.err = '';

        const ctrl = new AbortController();
        screenVideo.abort = ctrl;
        const q = ($('screen-quality') && $('screen-quality').value) || 'std';
        const wakeArg = wake ? '&wake=1' : '';
        const res = await fetch(`/api/screen/video?ts=${Date.now()}&q=${encodeURIComponent(q)}${wakeArg}`, {
            credentials: 'same-origin', signal: ctrl.signal
        });
        if (!res.ok) {
            let msg = 'HTTP ' + res.status;
            try { const j = await res.json(); if (j.error) msg = j.error; } catch (e) { }
            throw new Error(msg);
        }
        if (!res.body) throw new Error('浏览器拿不到流式响应');

        const codec = res.headers.get('X-Screen-Codec') || 'avc1.42E01E';
        if (!window.MediaSource) throw new Error('浏览器不支持 MediaSource');
        const mime = 'video/mp4; codecs="' + codec + '"';
        if (!MediaSource.isTypeSupported(mime)) throw new Error('不支持编码 ' + codec);

        const ms = new MediaSource();
        screenVideo.ms = ms;
        const video = $('screen-video');
        // 先切舞台再设 src：display:none 的 video 在部分 WebView 上不渲染首帧。
        // 顺便按真实分辨率钉住宽高比，避免加载前舞台高度塌成 0。
        $('screen-stage').classList.add('video');
        if (screenUI.info && screenUI.info.width) {
            video.style.aspectRatio = screenUI.info.width + ' / ' + screenUI.info.height;
        }
        video.src = URL.createObjectURL(ms);
        screenVideo.objURL = video.src;
        await new Promise((ok, fail) => {
            const t = setTimeout(() => fail(new Error('MediaSource 打开超时')), 6000);
            ms.addEventListener('sourceopen', () => { clearTimeout(t); ok(); }, { once: true });
            ms.addEventListener('error', () => { clearTimeout(t); fail(new Error('MediaSource 出错')); }, { once: true });
        });

        const sb = ms.addSourceBuffer(mime);
        screenVideo.sb = sb;
        screenVideo.codec = codec;

        const queue = screenVideo.queue;
        let pumping = false;
        // 定时泵：只靠 updateend 驱动的话，一旦某次 append 迟迟不结束，
        // 队列就会一直堆着没人推。25ms 兜一次底，代价可以忽略。
        if (screenVideo.pumpTimer) clearInterval(screenVideo.pumpTimer);
        screenVideo.pumpTimer = setInterval(() => pump(), 25);
        const pump = () => {
            if (pumping || !queue.length || screenVideo.sb !== sb) return;
            if (sb.updating || ms.readyState !== 'open') return;
            pumping = true;
            // 攒批再 append：手机出帧在 90~120fps，一帧一个 moof，
            // 逐帧 append 会让 SourceBuffer 一直处于 updating 状态，
            // 播放端只能干等（真机实测时间轴只能跑到实时的 30%）。
            // 一次拼 16 个 box（约 8 个片段、80ms 画面）能把这个开销摊掉。
            const n = Math.min(queue.length, 32);
            let total = 0;
            for (let i = 0; i < n; i++) total += queue[i].length;
            const merged = new Uint8Array(total);
            let off = 0;
            for (let i = 0; i < n; i++) { merged.set(queue[i], off); off += queue[i].length; }
            queue.splice(0, n);
            try {
                sb.appendBuffer(merged);
            } catch (err) {
                pumping = false;
                if (err && err.name === 'QuotaExceededError') {
                    // 缓冲撑爆：丢掉已播过的再继续，别整条断
                    queue.length = 0;
                    try { sb.remove(0, Math.max(0, video.currentTime - 0.5)); } catch (e) { }
                } else {
                    screenVideo.err = String((err && err.message) || err);
                }
            }
        };

        sb.addEventListener('updateend', () => {
            pumping = false;
            // 追帧：缓冲领先太多就往前跳，保证看的是「现在」而不是录像
            const b = video.buffered;
            if (b.length) {
                const end = b.end(b.length - 1);
                const start = b.start(0);
                if (video.currentTime < start || video.currentTime > end) {
                    video.currentTime = Math.max(start, end - 0.25);
                } else if (end - video.currentTime > 0.8) {
                    // 落后 0.8 秒以上就算掉队，直接贴到画面前沿。
                    // 监控画面要的是"现在"，不是补播。
                    video.currentTime = end - 0.15;
                }
                if (screenVideo.relink) screenVideo.relink = 0;   // 有画面就重置重连计数
            }
            pump();
        });
        sb.addEventListener('error', () => { screenVideo.err = 'SourceBuffer 出错'; });

        const split = makeBoxSplitter();
        let pendingFtyp = null;
        screenVideo.reader = res.body.getReader();

        (async () => {
            try {
                while (true) {
                    const { value, done } = await screenVideo.reader.read();
                    if (done) break;
                    for (const b of split.push(value)) {
                        // ftyp 单独 append 会被忽略，必须和 moov 拼成一个 init segment
                        if (b.type === 'ftyp') { pendingFtyp = b.data; continue; }
                        if (b.type === 'moov' && pendingFtyp) {
                            const one = new Uint8Array(pendingFtyp.length + b.data.length);
                            one.set(pendingFtyp, 0);
                            one.set(b.data, pendingFtyp.length);
                            queue.push(one);
                            pendingFtyp = null;
                            continue;
                        }
                        queue.push(b.data);
                        // 不能丢中间帧：H.264 的 P 帧依赖前帧，砍掉一个之后
                        // MSE 会整段拒绝，画面就定住不动（这正是之前"卡住"的
                        // 由来）。积压太多说明本机解码跟不上，直接重连拿新的
                        // IDR，画面闪一下但能立刻恢复流畅。
                        if (queue.length > 900) {
                            queue.length = 0;
                            if (screenVideo.abort) screenVideo.abort.abort();
                            screenVideo.relink = 0;
                            return;
                        }
                    }
                    pump();
                }
            } catch (err) {
                if (err && err.name !== 'AbortError') screenVideo.err = String(err.message || err);
            }
            if (!screenVideo.stopByUser && !screenVideo.err) screenVideo.err = '流已结束';
            // 服务端踢连接多半是分辨率变了（旋转屏幕），自动重连一次拿新参数。
            // 连续失败就停下来，别把浏览器拖进无限重连。
            // 服务端踢连接有两种：换分辨率、客户端跟不上。两种都该重连，
            // 所以放宽到 30 次；真的连不上（比如没 root）由错误信息兜住。
            if (!screenVideo.stopByUser && screenUI.live && screenVideo.relink < 30) {
                screenVideo.relink++;
                setTimeout(() => {
                    if (screenUI.live && !screenVideo.stopByUser) {
                        screenVideoStart(false).then(() => {
                            screenVideo.on = true;
                            screenVideo.relink = 0;
                            $('screen-stage').classList.add('video');
                        }).catch(() => { });
                    }
                }, 800);
            }
        })();

        try { await video.play(); } catch (e) { /* muted 自动播放一般不会被拦 */ }
    }

    let screenStatTimer = null;
    function screenStatStart() {
        screenStatStop();
        screenStatTimer = setInterval(async () => {
            if (!screenUI.live) return;
            try {
                const r = await api('/api/screen/video/info');
                screenVideo.fps = r.video.fps || 0;
                if (r.video.error) screenVideo.err = r.video.error;
                if (screenVideo.on) renderScreen();
            } catch (e) { }
        }, 2000);
    }
    function screenStatStop() {
        if (screenStatTimer) { clearInterval(screenStatTimer); screenStatTimer = null; }
    }

    function screenMsg(text, kind) {
        const el = $('screen-msg');
        if (el) el.textContent = text;
        if (kind) toast(kind, text);
    }

    function renderScreen() {
        const d = screenUI.info;
        if (!d) return;
        // Dozing 是"息屏但 AOD 还亮着"，画面里能看到锁屏时钟。
        // 只按 display_state 判会显示成"已熄屏"，而用户明明看得见画面，
        // 会以为投屏抓到的是残留帧。
        const aod = d.wakefulness === 'Dozing' && !d.blackout;
        const stateText = d.blackout ? '黑屏·画面照常'
            : d.display_state === 'ON' ? '亮屏'
            : aod ? '息屏常显(AOD)' : '已熄屏';
        const stageEl = $('screen-stage');
        const videoOn = screenVideo.on || (stageEl && stageEl.classList.contains('video'));
        const modeTag = videoOn ? 'H.264' : 'MJPEG';
        const fpsShow = videoOn ? screenVideo.fps : d.fps;
        $('screen-note').textContent = `${d.width}x${d.height} · ${stateText} · ${modeTag} ${fpsShow}fps`;
        const kv = [];
        const row = (k, v) => kv.push(`<div class="kv-row"><span>${esc(k)}</span><b>${esc(v)}</b></div>`);
        row('屏幕', `${d.display_state || '—'} / ${d.wakefulness || '—'}${aod ? '（锁屏常显，不是残留帧）' : ''}`);
        row('背光', d.max_brightness ? `${d.brightness} / ${d.max_brightness}` : '—');
        row('黑屏', d.blackout ? '开（画面照常）' : '关');
        row('节点', d.node || '未找到');
        if (d.error) row('错误', d.error);
        if (d.frame_error) row('取帧', d.frame_error);
        $('screen-kv').innerHTML = kv.join('');
        $('btn-screen-blackout').textContent = d.blackout ? '恢复亮屏' : '黑屏（画面保留）';
        const qSeg = $('frame-quality');
        if (qSeg && d.quality) {
            qSeg.querySelectorAll('button').forEach((b) => {
                b.classList.toggle('on', b.dataset.q === d.quality);
            });
        }
        const stayHint = $('screen-stayon-hint');
        if (stayHint) stayHint.hidden = !d.leftover_stay_on;

        // 熄屏时截出来就是一张黑图。不提示的话，用户会以为投屏坏了。
        const cover = $('screen-cover');
        if (screenUI.live) {
            cover.hidden = true;
        } else if (d.display_state !== 'ON' && !d.blackout) {
            cover.hidden = false;
            cover.textContent = '屏幕已熄灭，画面是黑的 · 点一下画面会自动唤醒再点';
        } else if (!screenUI.touched) {
            cover.hidden = false;
            cover.textContent = '画面未开始 · 点「实时画面」或「刷新一帧」';
        } else {
            cover.hidden = true;
        }
    }

    async function loadScreen() {
        try {
            screenUI.info = await api('/api/screen');
            renderScreen();
            return true;
        } catch (err) {
            $('screen-note').textContent = '读取失败：' + err.message;
            return false;
        }
    }

    async function screenLive(on, userGesture) {
        screenUI.live = on;
        screenUI.touched = true;
        $('btn-screen-live').textContent = on ? '停止实时' : '实时画面';

        if (!on) {
            screenVideoStop();
            screenStatStop();
            const cover = $('screen-cover');
            cover.hidden = false;
            cover.textContent = '已停止 · 点「实时画面」继续';
            $('screen-frame').src = `/api/screen/frame?ts=${Date.now()}`;
            return;
        }

        const mode = ($('screen-mode') && $('screen-mode').value) || 'auto';
        $('screen-cover').hidden = true;

        if (mode === 'mjpeg') {
            screenVideoStop();
            screenStatStop();
            $('screen-frame').src = `/api/screen/stream?ts=${Date.now()}`;
            screenMsg('兼容模式：MJPEG 逐帧推，约 1fps，但什么浏览器都能看');
            return;
        }

        // 屏幕熄着时服务端不再替我们叫醒手机（那会让手机莫名其妙亮屏），
        // 直接返回"先点唤醒"。这里只负责把话说清楚。
        const wasOff = screenUI.info && screenUI.info.display_state !== 'ON';

        screenMsg('正在拉起 H.264 硬编…');
        try {
            await screenVideoStart(!!userGesture);
            if (!screenUI.live) { screenVideoStop(); return; }  // 启动途中被停掉
            $('screen-stage').classList.add('video');
            screenVideo.on = true;
            screenStatStart();
            screenMsg(wasOff
                ? 'H.264 硬编直连 · 手机原本息屏，已按你的操作亮屏'
                : 'H.264 硬编直连 · ' + screenVideo.codec);
            renderScreen();
        } catch (err) {
            screenVideoStop();
            screenStatStop();
            $('screen-frame').src = `/api/screen/stream?ts=${Date.now()}`;
            if (String(err.message || '').indexOf('屏幕熄着') >= 0) {
                screenMsg('手机屏幕熄着，实时画面要先用「唤醒」点亮；现在显示的是常显(AOD)静帧，点一下画面也能唤醒并操作', 'warn');
            } else {
                screenMsg('视频模式不可用（' + err.message + '），已退回 MJPEG', 'err');
            }
        }
    }

    function screenRefreshFrame(delay) {
        if (screenUI.live) return;
        setTimeout(() => {
            if (!screenUI.live) $('screen-frame').src = `/api/screen/frame?ts=${Date.now()}`;
        }, delay || 0);
    }

    // 把鼠标位置换算成手机的物理坐标。
    // video 是 object-fit:contain，比例不符时会留黑边，必须扣掉黑边再换算；
    // img 的 rect 就是图本身，这套公式对两者都成立。
    function screenPoint(ev, el) {
        const d = screenUI.info;
        if (!d || !el) return null;
        const rect = el.getBoundingClientRect();
        if (!rect.width || !rect.height) return null;
        const vw = el.videoWidth || rect.width;
        const vh = el.videoHeight || rect.height;
        const scale = Math.min(rect.width / vw, rect.height / vh);
        const dw = vw * scale, dh = vh * scale;
        const ox = rect.left + (rect.width - dw) / 2;
        const oy = rect.top + (rect.height - dh) / 2;
        const x = Math.round(((ev.clientX - ox) / dw) * d.width);
        const y = Math.round(((ev.clientY - oy) / dh) * d.height);
        if (x < 0 || y < 0 || x > d.width || y > d.height) return null;
        return { x, y };
    }

    function screenFlash() {
        const stage = $('screen-stage');
        if (!stage) return;
        stage.classList.add('tapped');
        setTimeout(() => stage.classList.remove('tapped'), 160);
    }

    async function screenTapAtPoint(x, y) {
        screenFlash();
        lastTapPos = { x, y };
        const r = await post('/api/screen/tap', { x, y });
        if (!r.ok) { screenMsg('点击失败：' + r.error, 'err'); return; }
        // 熄屏时后端会先补一次唤醒再点，这句提示能解释"屏幕为什么亮了"
        if ((r.data && r.data.output || '').indexOf('已先唤醒') >= 0) {
            screenMsg(r.data.output, '');
            loadScreen();
        }
        if (!screenVideo.on) screenRefreshFrame(350);   // 视频模式流自己会推，不用额外刷
    }

    async function screenDragTo(from, to, ms) {
        const r = await post('/api/screen/swipe', { x1: from.x, y1: from.y, x2: to.x, y2: to.y, ms });
        if (!r.ok) { screenMsg('滑动失败：' + r.error, 'err'); return; }
        if ((r.data && r.data.output || '').indexOf('已先唤醒') >= 0) {
            screenMsg(r.data.output, '');
            loadScreen();
        }
        if (!screenVideo.on) screenRefreshFrame(380);
    }

    // 鼠标：点一下=点按，按住拖=滑动（跟真手机一样），松手才发。
    const screenDrag = { from: null, el: null, at: 0 };
    function bindScreenPointer(el) {
        if (!el) return;
        el.addEventListener('pointerdown', (ev) => {
            if (ev.button !== undefined && ev.button !== 0) return;
            const p = screenPoint(ev, el);
            if (!p) return;
            screenDrag.from = p;
            screenDrag.el = el;
            screenDrag.at = performance.now();
            if (el.setPointerCapture) { try { el.setPointerCapture(ev.pointerId); } catch (e) { /* 老浏览器算了 */ } }
        });
        el.addEventListener('pointerup', async (ev) => {
            const from = screenDrag.from;
            screenDrag.from = null;
            if (!from) return;
            const p = screenPoint(ev, el);
            const ms = Math.round(performance.now() - screenDrag.at);
            if (!p) return;
            const dist = Math.hypot(p.x - from.x, p.y - from.y);
            if (dist < 16 && ms < 900) {
                await screenTapAtPoint(from.x, from.y);
                return;
            }
            // 拖动距离按屏幕比例给个时长，短拖就是快速滑，长拖就慢一点
            const dur = Math.min(900, Math.max(120, ms));
            await screenDragTo(from, p, dur);
        });
        el.addEventListener('pointercancel', () => { screenDrag.from = null; });
    }

    async function screenKey(key) {
        const r = await post('/api/screen/key', { key });
        if (!r.ok) screenMsg('按键失败：' + r.error, 'err');
        screenRefreshFrame(450);
    }

    async function screenSwipe(dir) {
        const d = screenUI.info;
        if (!d) return;
        const cx = Math.round(d.width / 2);
        const top = Math.round(d.height * 0.35);
        const bottom = Math.round(d.height * 0.75);
        let body;
        if (dir === 'up') {
            body = { x1: cx, y1: bottom, x2: cx, y2: top, ms: 260 };
        } else if (dir === 'down') {
            body = { x1: cx, y1: top, x2: cx, y2: bottom, ms: 260 };
        } else {
            body = { x1: 8, y1: Math.round(d.height * 0.5), x2: Math.round(d.width * 0.6), y2: Math.round(d.height * 0.5), ms: 260 };
        }
        const r = await post('/api/screen/swipe', body);
        if (!r.ok) screenMsg('滑动失败：' + r.error, 'err');
        screenRefreshFrame(450);
    }

    function bindScreen() {
        $('btn-screen-live').addEventListener('click', () => screenLive(!screenUI.live, true));
        $('btn-screen-refresh').addEventListener('click', async () => {
            screenLive(false);
            await loadScreen();
        });
        $('btn-screen-wake').addEventListener('click', async () => {
            const r = await post('/api/screen/wake', {});
            screenMsg(r.ok ? (r.data.output || '已唤醒') : r.error, r.ok ? '' : 'err');
            setTimeout(loadScreen, 700);
            screenRefreshFrame(800);
        });
        const restoreBtn = $('btn-screen-restore-power');
        if (restoreBtn) {
            restoreBtn.addEventListener('click', async () => {
                const r = await api('/api/screen/restore-power', { method: 'POST', body: {} });
                $('screen-msg').textContent = r.ok ? r.output : ('还原失败：' + (r.error || ''));
                await loadScreen();
            });
        }
        $('btn-screen-blackout').addEventListener('click', async () => {
            const on = !(screenUI.info && screenUI.info.blackout);
            const r = await post('/api/screen/blackout', { enabled: on });
            if (!r.ok) { screenMsg(r.error, 'err'); return; }
            screenMsg(r.data.output || '已切换');
            await loadScreen();
            // 进出黑屏都会动 Display Power，重新拉一帧才看得到真实状态
            screenRefreshFrame(600);
        });
        $('btn-screen-key-home').addEventListener('click', () => screenKey('home'));
        $('btn-screen-key-back').addEventListener('click', () => screenKey('back'));
        $('btn-screen-key-recent').addEventListener('click', () => screenKey('recent'));
        $('btn-screen-swipe-up').addEventListener('click', () => screenSwipe('up'));
        $('btn-screen-swipe-down').addEventListener('click', () => screenSwipe('down'));
        $('btn-screen-swipe-back').addEventListener('click', () => screenSwipe('back'));
        $('btn-screen-send').addEventListener('click', async () => {
            const text = $('screen-text').value;
            const r = await post('/api/screen/text', { text });
            if (r.ok) {
                $('screen-text').value = '';
                screenMsg(r.data.output || '已发送');
                screenRefreshFrame(450);
            } else {
                screenMsg(r.error, 'err');
            }
        });
        $('screen-text').addEventListener('keydown', (e) => {
            if (e.key === 'Enter') {
                e.preventDefault();
                $('btn-screen-send').click();
            }
        });
        bindScreenPointer($('screen-frame'));
        bindScreenPointer($('screen-video'));
        // 切模式时如果正在播，直接按新模式重连
        $('screen-mode').addEventListener('change', () => {
            if (screenUI.live) screenLive(true, false);
        });
        // 换画质档：服务端要重启编码器，这边重连一次就吃到新尺寸了
        $('screen-quality').addEventListener('change', () => {
            if (screenUI.live && screenVideo.on) {
                screenMsg('正在切换画质…');
                screenVideoStart(false).then(() => { screenVideo.on = true; })
                    .catch((e) => screenMsg('切换失败：' + (e.message || e), 'err'));
            }
        });
        // 页面切到后台就把编码停掉，别一直烧电
        document.addEventListener('visibilitychange', () => {
            if (document.hidden && screenUI.live) screenLive(false);
        });
    }

    async function boot() {
        bind();
        bindExtras();
        initTabs();
        try {
            const res = await fetch('/api/state', { credentials: 'same-origin' });
            if (res.status === 401) {
                showLogin();
                return;
            }
            if (res.ok) enterApp();
            else showLogin();
        } catch (err) {
            showLogin();
        }
    }

    boot();



    // ---------------------------------------------------------------- 功能自检
    //
    // 面板在局域网的 http:// 上跑，navigator.clipboard 在非安全上下文里
    // 直接不可用（Chrome 只在 https / localhost 给）。所以复制必须带
    // execCommand 兜底，否则用户点「复制日志」只会看到一句"浏览器不允许"。
    const selfTest = { report: null, text: '', running: false };

    function copyText(text) {
        const fallback = () => new Promise((resolve, reject) => {
            const ta = document.createElement('textarea');
            ta.value = text;
            ta.style.position = 'fixed';
            ta.style.top = '-1000px';
            ta.style.opacity = '0';
            document.body.appendChild(ta);
            ta.focus();
            ta.select();
            ta.setSelectionRange(0, ta.value.length);
            let ok = false;
            try {
                ok = document.execCommand('copy');
            } catch (err) {
                ok = false;
            }
            document.body.removeChild(ta);
            ok ? resolve() : reject(new Error('复制被浏览器拒绝'));
        });
        if (navigator.clipboard && window.isSecureContext) {
            return navigator.clipboard.writeText(text).catch(fallback);
        }
        return fallback();
    }

    const ST_TAG = { ok: 'OK', warn: 'WARN', fail: 'FAIL', skip: 'SKIP' };

    function renderSelfTest(rep) {
        selfTest.report = rep;
        selfTest.text = rep.text || '';
        const s = rep.summary || {};
        $('selftest-note').textContent = `${rep.at || ''} · 用时 ${rep.took_ms || 0}ms${rep.mock ? ' · mock' : ''}`;
        $('selftest-summary').innerHTML = [
            ['ok', `OK ${s.ok || 0}`],
            ['warn', `WARN ${s.warn || 0}`],
            ['fail', `FAIL ${s.fail || 0}`],
            ['skip', `SKIP ${s.skip || 0}`],
        ].map(([k, t]) => `<span class="st-chip ${k}">${t}</span>`).join('');

        let html = '';
        let last = '';
        (rep.items || []).forEach((it) => {
            if (it.group !== last) {
                html += `<div class="st-group">${esc(it.group)}</div>`;
                last = it.group;
            }
            html += `<div class="st-item ${esc(it.status)}">`
                + `<span class="st-tag">${ST_TAG[it.status] || '?'}</span>`
                + `<span class="st-name">${esc(it.name)}</span>`
                + `<span class="st-detail">${esc(it.detail)}</span>`
                + `<span class="st-ms">${it.ms || 0}ms</span>`
                + '</div>';
        });
        $('selftest-list').innerHTML = html;
        $('selftest-log').value = selfTest.text;
    }

    async function runSelfTest() {
        if (selfTest.running) return;
        selfTest.running = true;
        const btn = $('btn-selftest');
        const old = btn.textContent;
        btn.disabled = true;
        btn.textContent = '自检中…';
        $('selftest-note').textContent = '正在逐项探测（约 3~10 秒）…';
        try {
            const rep = await api('/api/selftest', { method: 'POST' });
            renderSelfTest(rep);
            const s = rep.summary || {};
            if (s.fail) {
                toast('err', `自检完成：${s.fail} 项失败、${s.warn || 0} 项警告`, '失败项已在列表里标红，可以点「复制日志」发给别人看');
            } else if (s.warn) {
                toast('warn', `自检完成：${s.warn} 项警告`, '没有失败项');
            } else {
                toast('ok', '自检全部通过');
            }
        } catch (err) {
            $('selftest-note').textContent = '自检失败';
            toast('err', '自检没跑起来', err && err.message);
        } finally {
            selfTest.running = false;
            btn.disabled = false;
            btn.textContent = old;
        }
    }

    function bindSelfTest() {
        if (!$('btn-selftest')) return;
        $('btn-selftest').addEventListener('click', runSelfTest);

        $('btn-selftest-copy').addEventListener('click', async () => {
            if (!selfTest.text) {
                toast('warn', '还没自检过', '先点「开始自检」');
                return;
            }
            try {
                await copyText(selfTest.text);
                toast('ok', '自检日志已复制', '直接粘贴发出去就行');
            } catch (err) {
                // 最后兜底：把 textarea 选中，让人手动 Ctrl+C
                const ta = $('selftest-log');
                ta.focus();
                ta.select();
                toast('warn', '自动复制被拒，已帮你选中全文', '按 Ctrl+C 复制');
            }
        });

        $('btn-selftest-txt').addEventListener('click', () => {
            if (!selfTest.text) {
                toast('warn', '还没自检过', '先点「开始自检」');
                return;
            }
            const blob = new Blob([selfTest.text], { type: 'text/plain;charset=utf-8' });
            const a = document.createElement('a');
            a.href = URL.createObjectURL(blob);
            a.download = `selftest-${(selfTest.report && selfTest.report.at ? selfTest.report.at : '').replace(/[^0-9]/g, '')}.txt`;
            document.body.appendChild(a);
            a.click();
            setTimeout(() => {
                URL.revokeObjectURL(a.href);
                a.remove();
            }, 1000);
        });
    }

    // ---------------------------------------------------------------- 自动场景

    const sceneState = {
        rules: [],
        editingId: 0,
        snap: null,
        lastLoc: null,
    };

    function sceneRuleText(r) {
        const days = (r.days && r.days.length)
            ? r.days.map((d) => '日一二三四五六'[d]).join('')
            : '每天';
        const mode = r.mode === 'off' ? '关' : '开';
        return `${days} ${r.from}–${r.to} ${mode}`;
    }

    function renderScene(s) {
        if (!s) return;
        sceneState.snap = s;
        const cfg = s.config || {};
        const d = s.decision || {};
        const loc = s.location || {};
        const wifi = s.wifi || {};

        const now = $('scene-now');
        if (now) {
            let txt = '—';
            if (d.held) txt = '暂不干预（手动冷却中）';
            else if (d.desired === null || d.desired === undefined) txt = '没意见，保持现状';
            else txt = d.desired ? '当前结论：开热点' : '当前结论：关热点';
            now.textContent = txt;
            $('scene-now-why').textContent = d.why || '';
            const votes = $('scene-votes');
            if (votes) {
                votes.innerHTML = (d.votes || []).map((v) =>
                    `<span class="vote">· P${v.prio} ${v.on ? '开' : '关'} — ${esc(v.why)}</span>`
                ).join('') || '<span class="vote">· 没有规则命中</span>';
            }
        }

        if ($('scene-note')) {
            const parts = [];
            parts.push(`热点 ${s.active ? '开' : '关'}`);
            if (loc && loc.ok) {
                parts.push(`定位 ${loc.lat.toFixed(5)},${loc.lon.toFixed(5)} ±${Math.round(loc.acc_m || 0)}m`);
                if (typeof loc.age_s === 'number' && loc.age_s >= 0) parts.push(`${Math.round(loc.age_s / 60)} 分钟前`);
                if (typeof s.distance === 'number' && s.distance >= 0) parts.push(`距围栏 ${Math.round(s.distance)}m`);
            } else if (loc && loc.error) {
                parts.push('定位不可用');
            }
            if (wifi && wifi.ssid) parts.push(`WiFi ${wifi.ssid}`);
            $('scene-note').textContent = parts.join(' · ');
        }

        if ($('geo-state')) {
            if (!cfg.geo || !cfg.geo.enabled) $('geo-state').textContent = '未启用';
            else if (loc && loc.ok) $('geo-state').textContent = `${Math.round(s.distance)} 米`;
            else $('geo-state').textContent = '无有效定位';
        }
        if ($('geo-note')) {
            $('geo-note').textContent = loc && loc.ok
                ? `最后一次定位：${loc.provider} ±${Math.round(loc.acc_m || 0)}m，${loc.age_s >= 0 ? Math.round(loc.age_s / 60) + ' 分钟前' : '时间未知'}`
                : (loc && loc.error) || '—';
        }
        if ($('wifit-note')) {
            $('wifit-note').textContent = wifi.enabled
                ? (wifi.ssid ? `现在连着：${wifi.ssid}` : 'WiFi 开着但没连上任何网络')
                : 'WiFi 是关着的';
        }

        // 规则列表
        const list = $('scene-rules');
        if (list) {
            const rules = (cfg.schedules || []);
            const actives = {};
            (s.rules || []).forEach((x) => { actives[x.id] = x; });
            if (!rules.length) {
                list.innerHTML = '<div class="dim">还没有规则。比如「每天 08:00–22:00 开」，或「周五 22:00–次日 02:00 关」。</div>';
            } else {
                list.innerHTML = rules.map((r) => {
                    const a = actives[r.id] || {};
                    const cls = a.active ? 'rule-item on' : 'rule-item';
                    const next = a.next ? ` · 下次 ${a.next}` : '';
                    return `<div class="${cls}">
                        <span class="rule-name">${esc(r.name || '未命名')}</span>
                        <span class="rule-when">${esc(sceneRuleText(r))}${a.active ? ' · 生效中' : ''}${next}</span>
                        <span class="rule-spacer"></span>
                        <button class="btn btn-ghost" data-rule-edit="${r.id}">改</button>
                        <button class="btn btn-ghost" data-rule-del="${r.id}">删</button>
                    </div>`;
                }).join('');
                list.querySelectorAll('[data-rule-edit]').forEach((btn) => {
                    btn.addEventListener('click', () => startEditRule(Number(btn.dataset.ruleEdit)));
                });
                list.querySelectorAll('[data-rule-del]').forEach((btn) => {
                    btn.addEventListener('click', () => deleteRule(Number(btn.dataset.ruleDel)));
                });
            }
        }

        // 表单只在没在编辑时同步，避免把用户正在输的内容冲掉
        if (!sceneState.editingId) syncSceneForm(cfg);

        const log = $('scene-log');
        if (log) {
            const acts = (s.actions || []).slice().reverse();
            log.textContent = acts.length
                ? acts.map((a) => `${a.at}  [${a.rule}] ${a.ok ? '✓' : '✗'} ${a.detail}`).join('\n')
                : '还没有动作记录。';
        }
    }

    function syncSceneForm(cfg) {
        setVal('geo-enabled', cfg.geo && cfg.geo.enabled);
        setVal('geo-lat', cfg.geo && cfg.geo.lat ? cfg.geo.lat.toFixed(6) : '');
        setVal('geo-lon', cfg.geo && cfg.geo.lon ? cfg.geo.lon.toFixed(6) : '');
        setVal('geo-radius', cfg.geo && cfg.geo.radius_m);
        setVal('geo-hyst', cfg.geo && cfg.geo.hysteresis_m);
        setVal('geo-age', cfg.geo && cfg.geo.max_age_min);
        setVal('geo-mode', cfg.geo && cfg.geo.mode);
        setVal('geo-label', cfg.geo && cfg.geo.label);
        setVal('geo-auto', cfg.geo && cfg.geo.auto_enable);
        setVal('geo-speak', cfg.geo && cfg.geo.speak);
        setVal('wifit-enabled', cfg.wifi && cfg.wifi.enabled);
        setVal('wifit-ssids', cfg.wifi && (cfg.wifi.ssids || []).join(', '));
        setVal('wifit-delay', cfg.wifi && cfg.wifi.delay_sec);
        setVal('wifit-speak', cfg.wifi && cfg.wifi.speak);
        setVal('boot-enabled', cfg.boot && cfg.boot.enabled);
        setVal('boot-delay', cfg.boot && cfg.boot.delay_sec);
        setVal('boot-speak', cfg.boot && cfg.boot.speak);
        setVal('scene-enforce', cfg.enforce_on_window);
        setVal('scene-hold', cfg.manual_hold_min);
        setVal('scene-speakon', cfg.speak_on);
        setVal('scene-speakoff', cfg.speak_off);
    }

    function setVal(id, v) {
        const el = $(id);
        if (!el) return;
        if (el.type === 'checkbox') el.checked = !!v;
        else if (document.activeElement !== el) el.value = (v === undefined || v === null) ? '' : v;
    }

    function pickDays() {
        const out = [];
        document.querySelectorAll('#rule-days input:checked').forEach((el) => out.push(Number(el.value)));
        return out;
    }

    function setDays(days) {
        document.querySelectorAll('#rule-days input').forEach((el) => {
            el.checked = (days || []).includes(Number(el.value));
        });
    }

    function clearRuleForm() {
        sceneState.editingId = 0;
        $('rule-name').value = '';
        $('rule-from').value = '';
        $('rule-to').value = '';
        $('rule-mode').value = 'on';
        $('rule-speak').checked = true;
        setDays([]);
        $('btn-rule-save').textContent = '添加规则';
        $('btn-rule-cancel').hidden = true;
        $('rule-msg').textContent = '—';
    }

    function startEditRule(id) {
        const rules = (sceneState.snap && sceneState.snap.config && sceneState.snap.config.schedules) || [];
        const r = rules.find((x) => x.id === id);
        if (!r) return;
        sceneState.editingId = id;
        $('rule-name').value = r.name || '';
        $('rule-from').value = r.from || '';
        $('rule-to').value = r.to || '';
        $('rule-mode').value = r.mode || 'on';
        $('rule-speak').checked = !!r.speak;
        setDays(r.days || []);
        $('btn-rule-save').textContent = '保存修改';
        $('btn-rule-cancel').hidden = false;
        $('rule-msg').textContent = `正在编辑规则 #${id}`;
    }

    async function saveRule() {
        const body = {
            id: sceneState.editingId || 0,
            name: $('rule-name').value.trim(),
            from: $('rule-from').value.trim(),
            to: $('rule-to').value.trim(),
            mode: $('rule-mode').value,
            days: pickDays(),
            speak: $('rule-speak').checked,
            enabled: true,
        };
        if (!body.from || !body.to) {
            toast('warn', '开始和结束时间都要填', '格式 HH:MM，比如 08:00');
            return;
        }
        const r = await post('/api/scene/rule', body);
        if (!r.ok) {
            $('rule-msg').textContent = String(r.error || '保存失败');
            toast('err', '规则没保存上', r.error);
            return;
        }
        clearRuleForm();
        toast('ok', r.data.output || '已保存');
        if (r.data.scene) renderScene(r.data.scene);
    }

    async function deleteRule(id) {
        if (!window.confirm(`删除规则 #${id}？`)) return;
        const r = await post('/api/scene/rule', { id, delete: true });
        if (!r.ok) {
            toast('err', '删除失败', r.error);
            return;
        }
        toast('ok', r.data.output || '已删除');
        if (r.data.scene) renderScene(r.data.scene);
        if (sceneState.editingId === id) clearRuleForm();
    }

    function collectScene() {
        const base = (sceneState.snap && sceneState.snap.config) || {};
        const num = (id, dflt) => {
            const v = Number($(id).value);
            return Number.isFinite(v) && $(id).value !== '' ? v : dflt;
        };
        return {
            schedules: base.schedules || [],
            geo: {
                enabled: $('geo-enabled').checked,
                lat: Number($('geo-lat').value) || 0,
                lon: Number($('geo-lon').value) || 0,
                radius_m: num('geo-radius', 50),
                hysteresis_m: num('geo-hyst', 30),
                mode: $('geo-mode').value,
                max_age_min: num('geo-age', 10),
                auto_enable: $('geo-auto').checked,
                speak: $('geo-speak').checked,
                label: $('geo-label').value.trim(),
            },
            wifi: {
                enabled: $('wifit-enabled').checked,
                ssids: $('wifit-ssids').value.split(',').map((x) => x.trim()).filter(Boolean),
                mode: 'on',
                delay_sec: num('wifit-delay', 0),
                speak: $('wifit-speak').checked,
            },
            boot: {
                enabled: $('boot-enabled').checked,
                delay_sec: num('boot-delay', 25),
                speak: $('boot-speak').checked,
            },
            enforce_on_window: $('scene-enforce').checked,
            manual_hold_min: num('scene-hold', 15),
            speak_on: $('scene-speakon').checked,
            speak_off: $('scene-speakoff').checked,
        };
    }

    async function saveScene() {
        try {
            const r = await postMust('/api/scene', collectScene());
            toast('ok', r.output || '场景配置已保存');
            if (r.scene) renderScene(r.scene);
        } catch (err) {
            toast('bad', '保存失败', String(err.message || err));
        }
    }

    async function useCurrentLocation() {
        const msg = (text) => { $('geo-note').textContent = text; };
        msg('正在取当前位置…');
        try {
            // 先看面板自己能拿到什么（手机浏览器在手机上打开时 navigator 才有值）
            let lat = 0, lon = 0, acc = 0;
            if (navigator.geolocation) {
                const pos = await new Promise((resolve, reject) => {
                    navigator.geolocation.getCurrentPosition(resolve, reject, { timeout: 8000, maximumAge: 60000 });
                }).catch(() => null);
                if (pos) {
                    lat = pos.coords.latitude;
                    lon = pos.coords.longitude;
                    acc = pos.coords.accuracy || 0;
                }
            }
            if (!lat && !lon) {
                // 退一步用系统缓存
                const cur = await api('/api/scene/loc');
                if (cur && cur.location && cur.location.ok) {
                    lat = cur.location.lat;
                    lon = cur.location.lon;
                    acc = cur.location.acc_m || 0;
                }
            }
            if (!lat && !lon) {
                msg('拿不到坐标：浏览器没给定位权限，系统缓存也没有。把手机定位打开再试。');
                return;
            }
            const r = await post('/api/scene/loc', { lat, lon, acc, use_as_center: true, label: $('geo-label').value.trim() });
            $('geo-lat').value = lat.toFixed(6);
            $('geo-lon').value = lon.toFixed(6);
            msg(`已把当前点设为围栏中心 ±${Math.round(acc)}m`);
            if (sceneState.snap) renderScene(sceneState.snap);
        } catch (err) {
            msg('取坐标失败：' + String(err.message || err));
        }
    }

    async function runSceneOnce() {
        try {
            const r = await postMust('/api/scene/run', { force: true });
            $('scene-run-msg').textContent = '已跑一轮';
            if (r.scene) renderScene(r.scene);
        } catch (err) {
            $('scene-run-msg').textContent = String(err.message || err);
        }
    }

    function bindScene() {
        const on = (id, fn) => { const el = $(id); if (el) el.addEventListener('click', fn); };
        on('btn-rule-save', saveRule);
        on('btn-rule-cancel', clearRuleForm);
        on('btn-scene-save', saveScene);
        on('btn-geo-save', saveScene);
        on('btn-wifit-save', saveScene);
        on('btn-geo-here', useCurrentLocation);
        on('btn-scene-run', runSceneOnce);
    }

    // ---------------------------------------------------------------- 省电与耗电

    function renderPower(p) {
        if (!p) return;
        const cfg = p.config || {};
        setVal('power-enabled', cfg.enabled);
        setVal('power-saver', cfg.auto_saver_below);
        setVal('power-restore', cfg.auto_restore_above);
        setVal('power-temp', cfg.temp_limit_c);
        setVal('power-keep', cfg.keep_for_clients);
        if ($('power-profile') && document.activeElement !== $('power-profile')) {
            $('power-profile').value = cfg.profile || 'balanced';
        }
        if ($('power-applied')) {
            $('power-applied').textContent = p.applied ? `当前：${p.profile_name || p.applied}` : '当前：未干预（系统默认）';
        }
        if ($('power-note')) {
            $('power-note').textContent = p.baseline
                ? `基线已存（${p.baseline_at || '时间未知'}），可一键还原`
                : '还没动过频率，没有基线';
        }
        const box = $('power-policies');
        if (box) {
            box.innerHTML = (p.policies || []).map((x) =>
                `<div class="pol"><b>核 ${esc(x.cpus)}</b><span>${x.cur_mhz} / ${x.max_mhz} MHz</span>` +
                `<span class="cap">上限 ${x.percent}%（硬件 ${x.ceil_mhz}）· ${esc(x.governor)}</span></div>`
            ).join('') || '<div class="dim">读不到 cpufreq 节点</div>';
        }
        if ($('power-msg') && p.error) $('power-msg').textContent = p.error;
    }

    function collectPower() {
        return {
            enabled: $('power-enabled').checked,
            profile: $('power-profile').value,
            auto_saver_below: Number($('power-saver').value) || 20,
            auto_restore_above: Number($('power-restore').value) || 30,
            temp_limit_c: Number($('power-temp').value) || 42,
            keep_for_clients: $('power-keep').checked,
        };
    }

    async function savePower() {
        try {
            const r = await postMust('/api/power', collectPower());
            toast('ok', r.output || '已保存');
            if (r.power) renderPower(r.power);
        } catch (err) {
            toast('bad', '保存失败', String(err.message || err));
        }
    }

    async function applyPowerProfile() {
        const profile = $('power-profile').value;
        try {
            const r = await postMust('/api/power/profile', { profile });
            toast('ok', r.output || '已切换');
            if (r.power) renderPower(r.power);
        } catch (err) {
            toast('bad', '切换失败', String(err.message || err));
        }
    }

    async function restorePower() {
        try {
            const r = await postMust('/api/power/restore', {});
            toast('ok', r.output || '已还原');
            if (r.power) renderPower(r.power);
        } catch (err) {
            toast('bad', '还原失败', String(err.message || err));
        }
    }

    // ------------------------------------------------------- 后台防冻结（wakelock）

    function wakeDur(sec) {
        sec = Math.max(0, Math.round(Number(sec) || 0));
        if (sec < 60) return `${sec} 秒`;
        if (sec < 3600) return `${Math.floor(sec / 60)} 分钟`;
        const h = Math.floor(sec / 3600);
        const m = Math.floor((sec % 3600) / 60);
        return m ? `${h} 小时 ${m} 分` : `${h} 小时`;
    }

    function renderWake(w) {
        if (!w) return;
        const cfg = w.config || {};
        setVal('wake-enabled', cfg.enabled);
        setVal('wake-guard', cfg.guard);
        if (document.activeElement !== $('wake-min')) setVal('wake-min', cfg.min_level);
        if ($('wake-mode') && document.activeElement !== $('wake-mode')) {
            $('wake-mode').value = cfg.mode || 'hotspot';
        }
        const st = $('wake-state');
        if (st) {
            if (!w.available) {
                st.textContent = `系统不支持：${w.error || '没有 wake_lock 节点'}`;
            } else if (w.held) {
                st.textContent = `已持有 · ${w.held_since || '刚刚'} 起 ${wakeDur(w.held_sec)}`;
            } else {
                st.textContent = `未持有 · ${w.reason || '等下一轮判断'}`;
            }
        }
        const note = $('wake-note');
        if (note) {
            const bits = [];
            if (w.held) bits.push(`${w.reason || '—'}，看门狗${w.watchdog ? '在跑' : '没开'}`);
            else if (w.reason) bits.push(w.reason);
            if (cfg.enabled && cfg.mode === 'always') bits.push('一直持有会让待机耗电明显上升');
            if (cfg.enabled && cfg.mode === 'clients' && !w.held) bits.push('无设备在线时允许睡眠，定时任务可能晚点');
            note.textContent = bits.join(' · ') || '—';
        }
        const fz = $('wake-freeze');
        if (fz) {
            const age = Number(w.beat_age_s) || 0;
            if (!w.freeze_count) {
                fz.textContent = `心跳 ${age} 秒前 · 本进程启动以来没被冻过`;
            } else {
                fz.textContent = `心跳 ${age} 秒前 · 被冻住 ${w.freeze_count} 次，累计 ${wakeDur(w.freeze_sec)}` +
                    `（最长一次 ${wakeDur(w.max_gap_sec)}）`;
            }
        }
    }

    function collectWake() {
        return {
            enabled: $('wake-enabled').checked,
            mode: $('wake-mode').value,
            guard: $('wake-guard').checked,
            min_level: Number($('wake-min').value) || 0,
        };
    }

    async function saveWake() {
        try {
            const r = await postMust('/api/power/wake', collectWake());
            toast('ok', r.output || '已保存');
            if (r.wake) renderWake(r.wake);
        } catch (err) {
            toast('bad', '保存失败', String(err.message || err));
        }
    }

    async function refreshWake() {
        try {
            const r = await api('/api/power/wake');
            if (r.wake) renderWake(r.wake);
            toast('ok', r.wake && r.wake.held ? '当前正在持锁' : '当前没有持锁');
        } catch (err) {
            toast('bad', '读取失败', String(err.message || err));
        }
    }

    // ------------------------------------------------------- 开发者与调试

    function renderDev(d) {
        if (!d) return;
        const cfg = d.config || {};
        setVal('dev-enabled', cfg.enabled);
        setVal('dev-developer', cfg.developer);
        setVal('dev-usb', cfg.usb);
        setVal('dev-wifi', cfg.wifi);
        if (document.activeElement !== $('dev-port')) setVal('dev-port', cfg.port);
        const note = $('dev-note');
        if (note) note.textContent = d.mock ? 'mock 模式（没有真的写系统开关）' : '改完点保存，系统开关立即生效';
        const st = $('dev-state');
        if (st) {
            if (d.mock) {
                st.textContent = '本机模拟：开关只是记在配置里';
            } else {
                const bits = [
                    `系统实际：开发者${d.developer ? '开' : '关'} / USB${d.usb ? '开' : '关'} / 无线${d.wifi ? '开' : '关'}`,
                    d.port_active ? `TCP 端口 ${d.port_active}` : 'TCP 端口未接管',
                    d.adb_secure ? 'adb 需要授权（首次会弹窗）' : 'adb 免授权（注意安全）',
                ];
                if (d.last_msg) bits.push(`${d.last_at || ''} ${d.last_msg}`);
                st.textContent = bits.join(' · ');
            }
        }
    }

    function collectDev() {
        return {
            enabled: $('dev-enabled').checked,
            developer: $('dev-developer').checked,
            usb: $('dev-usb').checked,
            wifi: $('dev-wifi').checked,
            port: Number($('dev-port').value) || 0,
        };
    }

    async function saveDev(restart) {
        const body = collectDev();
        if (restart) body.restart = true;
        try {
            const r = await postMust('/api/dev', body);
            toast('ok', r.output || '已应用');
            if (r.dev) renderDev(r.dev);
        } catch (err) {
            toast('bad', '应用失败', String(err.message || err));
        }
    }

    function bindDev() {
        const on = (id, fn) => { const el = $(id); if (el) el.addEventListener('click', fn); };
        on('btn-dev-save', () => saveDev(false));
        on('btn-dev-restart', () => saveDev(true));
    }

    async function loadDrain(force) {
        const msg = $('drain-msg');
        if (msg) msg.textContent = '读取中（batterystats 有点大，等几秒）…';
        try {
            const r = await api('/api/power/drain' + (force ? '?force=1' : ''));
            if (msg) msg.textContent = r.ok ? '已读取' : (r.error || '读取失败');
            renderDrain(r.drain);
        } catch (err) {
            if (msg) msg.textContent = String(err.message || err);
        }
    }

    function renderDrain(d) {
        if (!d) return;
        $('drain-at').textContent = d.at || '—';
        const sum = $('drain-summary');
        if (sum) {
            sum.innerHTML = `系统估算 <b>${Math.round(d.computed || 0)} mAh</b>，电池实测放出 ` +
                `<b>${Math.round(d.actual_low || 0)}~${Math.round(d.actual_high || 0)} mAh</b>` +
                `（容量 ${Math.round(d.capacity || 0)}）。息屏 ${Math.round(d.off_screen || 0)} / 亮屏 ${Math.round(d.on_screen || 0)} mAh。`;
        }
        const list = $('drain-list');
        if (list) {
            const max = Math.max(1, ...(d.items || []).map((x) => x.mah));
            list.innerHTML = (d.items || []).map((x) => {
                const label = x.package ? `${x.label} · ${x.package}` : x.label;
                const w = Math.max(2, Math.round((x.mah / max) * 100));
                return `<div class="drain-row">
                    <span class="d-label" title="${esc(x.detail || '')}">${esc(label)}</span>
                    <span class="d-bar"><i style="width:${w}%"></i></span>
                    <span class="d-mah">${x.mah.toFixed(1)} mAh</span>
                    <span class="dim">${x.share}%</span>
                </div>`;
            }).join('');
        }
        const notes = $('drain-notes');
        if (notes) {
            notes.innerHTML = (d.notes || []).map((n) => `<p>· ${esc(n)}</p>`).join('');
        }
    }


    // ---------------------------------------------------------------- 配额 / 租约 / 最大连接数

    function renderQuota(s) {
        const p = s.router || {};
        const quotas = p.quotas || {};
        const names = (s.config && s.config.names) || {};
        const macs = Object.keys(quotas);
        const box = $('quota-list');
        if (!box) return;
        if (!macs.length) {
            box.innerHTML = '<div class="empty">还没有设备配额</div>';
        } else {
            box.innerHTML = macs.map((m) => {
                const q = quotas[m] || {};
                const act = q.action === 'block' ? '断网' : q.action === 'kick' ? '踢下线' : '限速';
                return `<div class="sch-row" data-mac="${esc(m)}">
                        <b>${esc(names[m] || m)}</b>
                        <span>${esc(String(q.daily_mb || 0))} MB / 天 · ${act}</span>
                        <button class="mini-x" data-quota-del="1">×</button>
                    </div>`;
            }).join('');
        }
        const sel = $('quota-mac');
        if (sel) {
            const known = (s.clients || []).slice();
            const cur = sel.value;
            sel.innerHTML = known.length
                ? known.map((c) => `<option value="${esc(c.mac)}">${esc(names[c.mac] || c.name || c.mac)}${c.ip ? ' · ' + esc(c.ip) : ''}</option>`).join('')
                : '<option value="">当前没有设备</option>';
            if (cur && known.some((c) => c.mac === cur)) sel.value = cur;
        }
    }

    function renderMaxClients(p) {
        if (!routerFilled) return;
        if ($('max-clients')) $('max-clients').value = p.max_clients || 0;
        if ($('kick-idle')) $('kick-idle').checked = !!p.kick_idle;
        if ($('leave-notify')) $('leave-notify').checked = !!p.notify_leave;
    }

    const leaseUI = { at: 0, busy: false };

    async function loadLeases(force) {
        if (!force && Date.now() - leaseUI.at < 20000) return;
        leaseUI.at = Date.now();
        const box = $('lease-list');
        if (!box) return;
        try {
            const d = await api('/api/router/leases');
            const list = d.leases || [];
            const names = (snap && snap.config && snap.config.names) || {};
            if (!list.length) {
                box.innerHTML = '<div class="empty">读不到租约</div>';
            } else {
                box.innerHTML = list.map((l) => {
                    const left = l.left_s > 0 ? Math.round(l.left_s / 60) + ' 分钟后到期' : '已过期';
                    return `<div class="sch-row">
                            <b>${esc(l.hostname || names[l.mac] || l.mac)}</b>
                            <span>${esc(l.ip)}</span>
                            <i>${esc(left)}</i>
                        </div>`;
                }).join('');
            }
            $('lease-note').textContent = d.error ? '读不到' : `${list.length} 条`;
            $('lease-help').textContent = d.error || '读的是 dnsmasq 的租约文件；有的 ROM 由 netd 内部 DHCP 提供、不落盘，那就读不到，不是面板的错。';
        } catch (err) {
            box.innerHTML = '<div class="empty">读取失败</div>';
        }
    }

    function bindQuota() {
        const add = $('btn-quota-add');
        if (add) add.addEventListener('click', async () => {
            const mac = $('quota-mac').value;
            if (!mac) return toast('warn', '没有可选设备');
            const mb = Number($('quota-mb').value) || 0;
            const act = $('quota-act').value;
            const r = await post('/api/router/quota', { action: 'set', mac, daily_mb: mb, act });
            toast(r.ok ? 'ok' : 'err', r.ok ? (r.output || '已保存') : r.error);
            loadEvents();
        });
        const box = $('quota-list');
        if (box) box.addEventListener('click', async (e) => {
            const btn = e.target.closest('[data-quota-del]');
            if (!btn) return;
            const row = btn.closest('.sch-row');
            const mac = row && row.dataset.mac;
            if (!mac) return;
            const r = await post('/api/router/quota', { action: 'remove', mac });
            toast(r.ok ? 'ok' : 'err', r.ok ? (r.output || '已取消') : r.error);
            loadEvents();
        });
        const save = $('btn-max-save');
        if (save) save.addEventListener('click', async () => {
            const n = Number($('max-clients').value) || 0;
            const r = await post('/api/router/notify', {
                max_clients: n,
                kick_idle: $('kick-idle').checked,
                notify_leave: $('leave-notify').checked,
            });
            toast(r.ok ? 'ok' : 'err', r.ok ? (r.output || '已保存') : r.error);
            loadEvents();
        });
    }

    // ---------------------------------------------------------------- 手机状态曲线

    async function loadPhoneHistory(force) {
        try {
            phoneChart.data = await api('/api/phone/history?minutes=' + phoneChart.minutes);
            drawPhoneHistory();
            if (!phoneHistFilled) {
                phoneHistFilled = true;
            }
        } catch (err) { /* 曲线失败不弹错 */ }
    }

    function startPhoneHistory() {
        stopPhoneHistory();
        loadPhoneHistory(true);
        phoneChart.timer = setInterval(() => loadPhoneHistory(false), 60000);
    }

    function stopPhoneHistory() {
        if (phoneChart.timer) { clearInterval(phoneChart.timer); phoneChart.timer = 0; }
    }

    const WAKE = {};

    function drawPhoneHistory() {
        const canvas = $('phone-chart');
        if (!canvas || !canvas.getContext) return;
        const d = phoneChart.data || {};
        const pts = (d.points || []).slice().sort((a, b) => a.t - b.t);
        const dpr = window.devicePixelRatio || 1;
        const cssW = Math.max(240, canvas.clientWidth || 600);
        const cssH = 180;
        if (canvas.width !== Math.round(cssW * dpr) || canvas.height !== Math.round(cssH * dpr)) {
            canvas.width = Math.round(cssW * dpr);
            canvas.height = Math.round(cssH * dpr);
        }
        const ctx = canvas.getContext('2d');
        ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
        ctx.clearRect(0, 0, cssW, cssH);
        if (!pts.length) {
            ctx.fillStyle = 'rgba(255,255,255,.45)';
            ctx.font = '12px system-ui, sans-serif';
            ctx.fillText('还没有采样，跑几分钟就会出来', 12, cssH / 2);
            $('phone-chart-note').textContent = '—';
            return;
        }
        const span = phoneChart.minutes * 60;
        const end = Date.now() / 1000;
        const start = end - span;
        const pad = 8;
        const x = (t) => pad + ((t - start) / span) * (cssW - pad * 2);
        const yPct = (v) => cssH - 18 - (v / 100) * (cssH - 36);

        // 网格：25/50/75%
        ctx.strokeStyle = 'rgba(255,255,255,.06)';
        ctx.lineWidth = 1;
        [25, 50, 75].forEach((v) => {
            const y = yPct(v);
            ctx.beginPath(); ctx.moveTo(pad, y); ctx.lineTo(cssW - pad, y); ctx.stroke();
        });

        // 充电区间涂底
        ctx.fillStyle = 'rgba(76, 217, 100, .10)';
        let segStart = null;
        let lastT = 0;
        pts.forEach((p) => {
            if (p.charging && segStart === null) segStart = p.t;
            if (!p.charging && segStart !== null) {
                ctx.fillRect(x(segStart), pad, Math.max(1, x(p.t) - x(segStart)), cssH - 2 * pad);
                segStart = null;
            }
            lastT = p.t;
        });
        if (segStart !== null) ctx.fillRect(x(segStart), pad, Math.max(1, x(lastT) - x(segStart)), cssH - 2 * pad);

        // 采集断档（手机息屏后系统会冻结后台进程）超过 2.5 分钟就断开，
        // 别用一条直线把 8 分钟的空洞连起来骗人
        const GAP = 150;
        let gaps = 0;
        pts.forEach((p, i) => { if (i && p.t - pts[i - 1].t > GAP) gaps++; });

        // 电量线
        ctx.strokeStyle = '#4cd964';
        ctx.lineWidth = 2;
        ctx.beginPath();
        pts.forEach((p, i) => {
            const px = x(p.t), py = yPct(p.level);
            if (!i || p.t - pts[i - 1].t > GAP) ctx.moveTo(px, py);
            else ctx.lineTo(px, py);
        });
        ctx.stroke();

        // 温度线（按 20~50℃ 映射）
        ctx.strokeStyle = '#ff9f0a';
        ctx.lineWidth = 1.6;
        ctx.beginPath();
        pts.forEach((p, i) => {
            const v = Math.max(20, Math.min(50, p.temp));
            const py = cssH - pad - ((v - 20) / 30) * (cssH - 2 * pad);
            if (!i || p.t - pts[i - 1].t > GAP) ctx.moveTo(x(p.t), py);
            else ctx.lineTo(x(p.t), py);
        });
        ctx.stroke();

        // 信号（-140 ~ -40 dBm 映射到 0~100%）
        ctx.strokeStyle = 'rgba(90, 160, 255, .85)';
        ctx.lineWidth = 1.4;
        ctx.beginPath();
        let started = false;
        let prevRsrp = null;
        pts.forEach((p) => {
            if (!p.rsrp || p.rsrp > 0) { started = false; prevRsrp = null; return; }
            const v = Math.max(0, Math.min(100, ((p.rsrp + 140) / 100) * 100));
            const py = yPct(v);
            const brk = prevRsrp !== null && p.t - prevRsrp > GAP;
            if (!started || brk) { ctx.moveTo(x(p.t), py); started = true; }
            else ctx.lineTo(x(p.t), py);
            prevRsrp = p.t;
        });
        ctx.stroke();

        // 点太少的时候（刚装、刚重启）线画不出来，直接打点，别让人以为坏了
        if (pts.length < 3) {
            pts.forEach((p) => {
                ctx.fillStyle = '#4cd964';
                ctx.beginPath(); ctx.arc(x(p.t), yPct(p.level), 3, 0, Math.PI * 2); ctx.fill();
            });
        }

        // 坐标轴：没有刻度的曲线等于没画，横轴标时间、纵轴标百分比
        const hhmm = (sec) => {
            const dt = new Date(sec * 1000);
            return String(dt.getHours()).padStart(2, '0') + ':' + String(dt.getMinutes()).padStart(2, '0');
        };
        const axisLabel = (txt, px, py, align) => {
            ctx.save();
            ctx.font = '10px system-ui, sans-serif';
            ctx.textAlign = align || 'center';
            ctx.fillStyle = 'rgba(255,255,255,.42)';
            ctx.fillText(txt, px, py);
            ctx.restore();
        };
        for (let i = 0; i <= 4; i++) {
            const tt = start + (span * i) / 4;
            const px = x(tt);
            ctx.strokeStyle = 'rgba(255,255,255,.05)';
            ctx.lineWidth = 1;
            ctx.beginPath(); ctx.moveTo(px, pad); ctx.lineTo(px, cssH - 16); ctx.stroke();
            axisLabel(hhmm(tt), Math.min(cssW - 18, Math.max(18, px)), cssH - 3);
        }
        [0, 50, 100].forEach((v) => {
            axisLabel(v + '%', pad + 2, Math.max(9, Math.min(cssH - 20, yPct(v) + 3)), 'left');
        });
        if (pts.length < 3) {
            ctx.save();
            ctx.font = '11px system-ui, sans-serif';
            ctx.fillStyle = 'rgba(255,255,255,.5)';
            ctx.fillText('采样还不够（每分钟 1 点），5 分钟后就能连成线', pad + 4, pad + 14);
            ctx.restore();
        }

        const minLv = d.min_level, maxT = d.max_temp;
        let note = `最低 ${minLv}% · 最高 ${maxT ? maxT.toFixed(1) : '—'}℃ · ${pts.length} 点`;
        if (gaps) note += ` · 断档 ${gaps} 处（息屏时进程被冻结）`;
        $('phone-chart-note').textContent = note;
    }

    function bindPhoneHistory() {
        const seg = $('ph-range');
        if (!seg) return;
        seg.addEventListener('click', (e) => {
            const b = e.target.closest('button');
            if (!b) return;
            seg.querySelectorAll('button').forEach((x) => x.classList.toggle('on', x === b));
            phoneChart.minutes = Number(b.dataset.m) || 360;
            phoneHistFilled = false;
            loadPhoneHistory(true);
        });
    }

    // ---------------------------------------------------------------- 上游守护

    let upstreamFilled = false;

    function renderUpstreamGuard(s) {
        const box = $('ug-state');
        if (!box) return;
        const u = (s && s.upstream) || {};
        const on = !!u.enabled;
        const down = !!u.down;
        box.textContent = !on ? '未开启' : down ? `已断 ${Math.round((u.down_for_s || 0) / 60)} 分钟` : '正常';
        box.className = 'dim' + (on && down ? ' warn' : '');
        const parts = [];
        if (u.target) parts.push(`目标 ${u.target}`);
        if (u.interval) parts.push(`每 ${u.interval} 秒`);
        if (typeof u.last_rtt_ms === 'number') parts.push(`延迟 ${u.last_rtt_ms.toFixed(0)} ms`);
        if (u.misses) parts.push(`连续失败 ${u.misses}`);
        $('ug-note').textContent = parts.join(' · ') || '—';
        if (!upstreamFilled) {
            upstreamFilled = true;
            if ($('ug-enabled')) $('ug-enabled').checked = on;
            if ($('ug-target')) $('ug-target').value = u.target || '223.5.5.5';
            if ($('ug-interval')) $('ug-interval').value = u.interval || 60;
            if ($('ug-fails')) $('ug-fails').value = u.fails || 3;
            const c = u.config || {};
            if ($('ug-speak')) $('ug-speak').checked = c.speak !== false;
            if ($('ug-notify')) $('ug-notify').checked = c.notify !== false;
        }
    }

    function bindUpstreamGuard() {
        const payload = (probe) => ({
            enabled: $('ug-enabled').checked,
            target: $('ug-target').value.trim(),
            interval: Number($('ug-interval').value) || 60,
            fails: Number($('ug-fails').value) || 3,
            speak: $('ug-speak').checked,
            notify: $('ug-notify').checked,
            probe: !!probe,
        });
        const save = $('btn-ug-save');
        if (save) save.addEventListener('click', async () => {
            const r = await post('/api/upstream', payload(false));
            toast(r.ok ? 'ok' : 'err', r.ok ? (r.output || '已保存') : r.error);
            upstreamFilled = false;
            pollOnce();
        });
        const probe = $('btn-ug-probe');
        if (probe) probe.addEventListener('click', async () => {
            probe.disabled = true;
            const r = await post('/api/upstream', payload(true));
            probe.disabled = false;
            toast(r.ok ? 'ok' : 'err', r.ok ? (r.output || '探过了') : r.error);
            upstreamFilled = false;
            pollOnce();
        });
    }

    // ---------------------------------------------------------------- Token / 备份 / 自更新

    async function loadToken() {
        try {
            const d = await api('/api/api-token');
            $('token-note').textContent = d.enabled ? '已开启' : '未开启';
            if (d.enabled && $('in-api-token')) $('in-api-token').value = d.token_masked || '';
        } catch (err) { /* 忽略 */ }
    }

    function bindToken() {
        const save = $('btn-token-save');
        if (save) save.addEventListener('click', async () => {
            const t = $('in-api-token').value.trim();
            const r = await post('/api/api-token', { action: 'set', token: t });
            toast(r.ok ? 'ok' : 'err', r.ok ? (r.output || '已保存') : r.error);
            loadToken();
        });
        const gen = $('btn-token-gen');
        if (gen) gen.addEventListener('click', async () => {
            const r = await post('/api/api-token', { action: 'generate' });
            if (r.ok && r.token) {
                $('in-api-token').value = r.token;
                toast('ok', '已生成，复制走存好（页面只显示这一次）');
            } else {
                toast('err', r.error || '生成失败');
            }
            $('token-note').textContent = r.ok ? '已开启' : $('token-note').textContent;
        });
        const clr = $('btn-token-clear');
        if (clr) clr.addEventListener('click', async () => {
            const r = await post('/api/api-token', { action: 'clear' });
            toast(r.ok ? 'ok' : 'err', r.ok ? (r.output || '已关闭') : r.error);
            $('in-api-token').value = '';
            $('token-note').textContent = '未开启';
        });
        const exp = $('btn-backup-export');
        if (exp) exp.addEventListener('click', () => {
            const a = document.createElement('a');
            a.href = '/api/backup/export?ts=' + Date.now();
            a.download = '';
            document.body.appendChild(a);
            a.click();
            a.remove();
            toast('ok', '开始下载备份');
        });
        const impBtn = $('btn-backup-import');
        const file = $('backup-file');
        if (impBtn && file) {
            impBtn.addEventListener('click', () => file.click());
            file.addEventListener('change', async () => {
                const f = file.files && file.files[0];
                if (!f) return;
                if (!confirm('还原会覆盖当前的配置与统计，确定？')) { file.value = ''; return; }
                try {
                    const res = await fetch('/api/backup/import', {
                        method: 'POST', credentials: 'same-origin', body: f,
                    });
                    const d = await res.json().catch(() => ({}));
                    if (res.ok && d.ok !== false) toast('ok', d.output || '已还原');
                    else toast('err', d.error || ('HTTP ' + res.status));
                } catch (err) {
                    toast('err', '上传失败：' + err.message);
                }
                file.value = '';
            });
        }
    }

    async function loadUpdate() {
        try {
            const d = await api('/api/update');
            $('update-version').textContent = d.version || '—';
            if ($('in-update-url') && !$('in-update-url').value) $('in-update-url').value = d.url || '';
            if ($('in-update-sha') && !$('in-update-sha').value) $('in-update-sha').value = d.sha256 || '';
            $('update-note').textContent = d.self_path ? d.self_path : '—';
        } catch (err) { /* 忽略 */ }
    }

    function bindUpdate() {
        const save = $('btn-update-save');
        if (save) save.addEventListener('click', async () => {
            const r = await post('/api/update', {
                action: 'set', url: $('in-update-url').value.trim(), sha256: $('in-update-sha').value.trim(),
            });
            toast(r.ok ? 'ok' : 'err', r.ok ? (r.output || '已保存') : r.error);
        });
        const dl = $('btn-update-download');
        if (dl) dl.addEventListener('click', async () => {
            dl.disabled = true;
            $('update-msg').textContent = '下载中…';
            const r = await post('/api/update', {
                action: 'download', url: $('in-update-url').value.trim(), sha256: $('in-update-sha').value.trim(),
            });
            dl.disabled = false;
            $('update-msg').textContent = r.ok ? (r.output || '下载完成') : (r.error || '下载失败');
            toast(r.ok ? 'ok' : 'err', r.ok ? '下载完成' : (r.error || '下载失败'));
        });
        const ap = $('btn-update-apply');
        if (ap) ap.addEventListener('click', async () => {
            if (!confirm('现在替换正在运行的二进制？下次启动生效。')) return;
            const r = await post('/api/update', { action: 'apply' });
            $('update-msg').textContent = r.ok ? (r.output || '已替换') : (r.error || '替换失败');
            toast(r.ok ? 'ok' : 'err', r.ok ? '已替换，重启进程生效' : (r.error || '替换失败'));
        });
    }

    // ---------------------------------------------------------------- 投屏手势 / 存帧

    let lastTapPos = { x: 0, y: 0 };

    function rememberTapPos() {
        // 画面上的点击已经算过一次坐标，这里用最后一次已知位置
        return lastTapPos;
    }

    function bindScreenGestures() {
        const long = $('btn-screen-long');
        if (long) long.addEventListener('click', async () => {
            const p = lastFramePos();
            const r = await post('/api/screen/gesture', { kind: 'longpress', x: p.x, y: p.y });
            $('screen-msg').textContent = r.ok ? (r.output || '已长按') : (r.error || '失败');
        });
        const dbl = $('btn-screen-double');
        if (dbl) dbl.addEventListener('click', async () => {
            const p = lastFramePos();
            const r = await post('/api/screen/gesture', { kind: 'doubletap', x: p.x, y: p.y });
            $('screen-msg').textContent = r.ok ? (r.output || '已双击') : (r.error || '失败');
        });
        const sv = $('btn-screen-save');
        if (sv) sv.addEventListener('click', async () => {
            const r = await post('/api/screen/save', {});
            toast(r.ok ? 'ok' : 'err', r.ok ? (r.output || '已保存') : (r.error || '保存失败'));
            if (r.ok) loadShots();
        });
    }

    // 画面中心作为「长按 / 双击」默认位置（用户点画面时会被记录）
    function lastFramePos() {
        if (lastTapPos.x || lastTapPos.y) return lastTapPos;
        const img = $('screen-frame');
        const w = (img && img.naturalWidth) || 540;
        const h = (img && img.naturalHeight) || 1200;
        return { x: Math.round(w / 2), y: Math.round(h / 2) };
    }

    async function loadShots() {
        const box = $('shot-list');
        if (!box) return;
        try {
            const d = await api('/api/screen/shots');
            const list = d.shots || [];
            if (!list.length) { box.hidden = true; return; }
            box.hidden = false;
            box.innerHTML = list.slice(0, 6).map((x) =>
                `<a class="shot-item" href="/api/screen/shot?name=${encodeURIComponent(x.name)}" target="_blank" rel="noopener">
                    <img src="/api/screen/shot?name=${encodeURIComponent(x.name)}" alt="${esc(x.name)}">
                    <span>${esc(x.name.slice(4, 15))}</span>
                </a>`
            ).join('');
        } catch (err) { /* 忽略 */ }
    }

    // pollOnce：改完设置立刻回读一次状态，不用等下一轮轮询
    function pollOnce() {
        api('/api/state').then(render).catch(() => {});
    }

    function bindExtras() {
        bindQuota();
        bindPhoneHistory();
        bindUpstreamGuard();
        bindToken();
        bindUpdate();
        bindDev();
        bindScreenGestures();
        pollOnce();
    }

    function bindPower() {
        const on = (id, fn) => { const el = $(id); if (el) el.addEventListener('click', fn); };
        on('btn-power-save', savePower);
        on('btn-power-apply', applyPowerProfile);
        on('btn-power-restore', restorePower);
        on('btn-drain-load', () => loadDrain(false));
        on('btn-drain-force', () => loadDrain(true));
        on('btn-wake-save', saveWake);
        on('btn-wake-now', refreshWake);
    }
})();
