// Incident replay: plays a recorded Incident (scenarios/*.json) step by step.
(function () {
  'use strict';

  var SOURCES = ['prometheus', 'loki', 'kubernetes'];
  var SOURCE_NAMES = { prometheus: 'Prometheus', loki: 'Loki', kubernetes: 'Kubernetes', alertmanager: 'Alertmanager' };
  var STEP_MS = 750;

  var reducedMotion = window.matchMedia('(prefers-reduced-motion: reduce)');
  var feed = document.getElementById('feed');
  var statusPill = document.getElementById('status');
  var incidentId = document.getElementById('incident-id');
  var announcer = document.getElementById('announcer');
  var triggerBtn = document.getElementById('trigger');
  var restartBtn = document.getElementById('restart');
  var skipBtn = document.getElementById('skip');

  var cache = {};
  var timer = 0;
  var run = null; // { inc, firing: [elements], resolved: [elements], resolveBtn }

  // ---------- tiny DOM helpers (text only: no innerHTML except escaped markdown) ----------

  function h(tag, cls, children) {
    var node = document.createElement(tag);
    if (cls) node.className = cls;
    (children || []).forEach(function (c) {
      node.appendChild(typeof c === 'string' ? document.createTextNode(c) : c);
    });
    return node;
  }

  function sourceTag(source) {
    return h('span', 'tag src-' + source, [SOURCE_NAMES[source] || source]);
  }

  function clock(ts) {
    return new Date(ts).toISOString().slice(11, 19);
  }

  function time(ts) {
    var t = h('time', '', [clock(ts)]);
    t.setAttribute('datetime', ts);
    return t;
  }

  // ---------- markdown: headings, lists, bold, inline code, code blocks; HTML escaped ----------

  function escapeHTML(s) {
    return s.replace(/[&<>"']/g, function (c) {
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
    });
  }

  function inline(s) {
    var parts = s.split('`');
    if (parts.length % 2 === 0) parts[parts.length - 2] += '`' + parts.pop(); // unclosed backtick
    return parts.map(function (p, i) {
      if (i % 2) return '<code>' + escapeHTML(p) + '</code>';
      return escapeHTML(p).replace(/\*\*(.+?)\*\*/g, '<strong>$1</strong>');
    }).join('');
  }

  function markdown(src) {
    var lines = src.replace(/\r\n?/g, '\n').split('\n');
    var out = [];
    var para = [];
    var list = null;
    var m;

    function flushPara() {
      if (para.length) out.push('<p>' + inline(para.join(' ')) + '</p>');
      para = [];
    }
    function closeList() {
      if (list) out.push('</' + list + '>');
      list = null;
    }

    for (var i = 0; i < lines.length; i++) {
      var line = lines[i];
      if (/^```/.test(line)) {
        flushPara();
        closeList();
        var code = [];
        for (i++; i < lines.length && !/^```/.test(lines[i]); i++) code.push(lines[i]);
        out.push('<pre><code>' + escapeHTML(code.join('\n')) + '</code></pre>');
      } else if ((m = /^(#{1,6})\s+(.*)$/.exec(line))) {
        flushPara();
        closeList();
        var level = Math.min(m[1].length + 2, 6); // the page already has h1/h2
        out.push('<h' + level + '>' + inline(m[2]) + '</h' + level + '>');
      } else if ((m = /^\s*(?:([-*])|\d+\.)\s+(.*)$/.exec(line))) {
        flushPara();
        var type = m[1] ? 'ul' : 'ol';
        if (list !== type) {
          closeList();
          out.push('<' + type + '>');
          list = type;
        }
        out.push('<li>' + inline(m[2]) + '</li>');
      } else if (/^\s*$/.test(line)) {
        flushPara();
        closeList();
      } else {
        closeList();
        para.push(line.trim());
      }
    }
    flushPara();
    closeList();
    return out.join('\n');
  }

  // ---------- building the steps of a scenario ----------

  function sparkline(values, threshold) {
    var ns = 'http://www.w3.org/2000/svg';
    var nums = values.map(function (v) { return Number(v[1]); });
    var max = Math.max.apply(null, nums.concat([threshold || 0])) || 1;
    var w = 300, hgt = 48, pad = 3;
    var x = function (i) { return (i / (nums.length - 1)) * w; };
    var y = function (v) { return hgt - pad - (v / max) * (hgt - 2 * pad); };
    var svg = document.createElementNS(ns, 'svg');
    svg.setAttribute('viewBox', '0 0 ' + w + ' ' + hgt);
    svg.setAttribute('preserveAspectRatio', 'none');
    svg.setAttribute('aria-hidden', 'true');
    if (threshold) {
      var th = document.createElementNS(ns, 'line');
      th.setAttribute('x1', 0); th.setAttribute('x2', w);
      th.setAttribute('y1', y(threshold)); th.setAttribute('y2', y(threshold));
      th.setAttribute('stroke', '#ff6b5e'); th.setAttribute('stroke-dasharray', '4 4');
      th.setAttribute('vector-effect', 'non-scaling-stroke');
      svg.appendChild(th);
    }
    var path = document.createElementNS(ns, 'polyline');
    path.setAttribute('points', nums.map(function (v, i) { return x(i) + ',' + y(v); }).join(' '));
    path.setAttribute('fill', 'none');
    path.setAttribute('stroke', 'currentColor');
    path.setAttribute('stroke-width', '2');
    path.setAttribute('vector-effect', 'non-scaling-stroke');
    svg.appendChild(path);
    return svg;
  }

  function evidenceCard(ev) {
    var card = h('article', 'ev', [
      h('h5', '', [ev.title]),
      h('p', 'mono muted', [ev.kind + ' · ', time(ev.timestamp)]),
      h('p', '', [ev.summary])
    ]);
    card.style.borderTopColor = 'var(--' + ev.source + ')';
    if (ev.data && ev.data.values) {
      var spark = sparkline(ev.data.values, ev.data.threshold);
      spark.style.color = 'var(--' + ev.source + ')';
      card.appendChild(spark);
    }
    if (ev.data && ev.data.lines) card.appendChild(h('pre', '', [ev.data.lines.join('\n')]));
    return card;
  }

  function analysisCard(a, title) {
    var timeline = h('ol', 'timeline', a.timeline.map(function (t) {
      return h('li', '', [time(t.timestamp), sourceTag(t.source), t.description]);
    }));
    var dl = h('dl', 'kv', [
      h('dt', '', ['summary']), h('dd', '', [a.summary]),
      h('dt', '', ['probableCause']), h('dd', '', [a.probableCause])
    ]);
    return h('section', 'step step-triage', [
      h('div', 'step-head', [h('h3', '', [title]), h('span', 'tag', [a.model + (a.llm ? ' · LLM' : ' · deterministic')])]),
      dl,
      h('h4', 'mono muted', ['timeline']),
      timeline
    ]);
  }

  function build(inc) {
    var alert = inc.alerts[0];
    var triage = inc.analyses.filter(function (a) { return a.mode === 'triage'; })[0];
    var post = inc.analyses.filter(function (a) { return a.mode === 'postmortem'; })[0];
    var firing = [];
    var resolved = [];
    var step = function (list, node, say) { node.hidden = true; node.dataset.say = say || ''; list.push(node); feed.appendChild(node); };

    var labels = h('ul', 'labels', Object.keys(inc.commonLabels).map(function (k) {
      return h('li', '', [k + '=' + inc.commonLabels[k]]);
    }));
    step(firing, h('section', 'step step-alert', [
      h('div', 'step-head', [h('span', 'pill pill-firing', ['firing']), h('h3', '', [inc.commonLabels.alertname]), sourceTag('alertmanager')]),
      h('p', '', [alert.annotations.summary]),
      h('p', 'muted', [alert.annotations.description]),
      labels,
      h('p', 'mono muted', ['startsAt ', time(alert.startsAt), ' · groupKey ' + inc.groupKey])
    ]), 'Alert firing: ' + inc.commonLabels.alertname);

    step(firing, h('p', 'working', ['Incident ' + inc.id + ' opened. Collectors running in parallel: Prometheus, Loki, Kubernetes.']));

    var lanesBox = h('div', 'lanes');
    var lanes = {};
    SOURCES.forEach(function (s) {
      lanes[s] = h('div', 'lane', [h('h4', 'lane-title src-' + s, [SOURCE_NAMES[s]])]);
      lanesBox.appendChild(lanes[s]);
    });
    step(firing, h('section', 'step', [h('div', 'step-head', [h('h3', '', ['Evidence'])]), lanesBox]));
    // Interleave the sources so each lane fills in turn.
    var bySource = SOURCES.map(function (s) { return inc.evidence.filter(function (e) { return e.source === s; }); });
    for (var round = 0; bySource.some(function (l) { return l[round]; }); round++) {
      bySource.forEach(function (l) {
        var ev = l[round];
        if (!ev) return;
        var card = evidenceCard(ev);
        card.hidden = true;
        card.dataset.say = 'Evidence from ' + SOURCE_NAMES[ev.source] + ': ' + ev.title;
        lanes[ev.source].appendChild(card);
        firing.push(card);
      });
    }

    step(firing, h('p', 'working', ['Evidence sent to the summarizer (' + triage.model + ').']));
    step(firing, analysisCard(triage, 'Triage'), 'Triage ready');

    var resolveBtn = h('button', 'btn btn-primary', ['Resolve']);
    resolveBtn.type = 'button';
    step(firing, h('section', 'step resolve-row', [
      resolveBtn,
      h('p', '', ['In the demo, ', h('code', '', ['make chaos-reset']), ' ends the failure and Alertmanager sends the resolved notification.'])
    ]), 'Triage done. Press Resolve to end the incident.');

    step(resolved, h('section', 'step step-resolved', [
      h('div', 'step-head', [h('span', 'pill pill-resolved', ['resolved']), h('h3', '', [inc.commonLabels.alertname])]),
      h('p', 'mono muted', ['startedAt ', time(inc.startedAt), ' · endedAt ', time(inc.endedAt)])
    ]), 'Incident resolved');
    step(resolved, h('p', 'working', ['Evidence collected again; summarizer writing the postmortem draft.']));

    var body = h('div', 'markdown');
    body.innerHTML = markdown(post.postmortemMarkdown);
    var postHead = h('h3', '', ['Postmortem draft']);
    postHead.tabIndex = -1;
    step(resolved, h('section', 'step step-triage', [
      h('div', 'step-head', [postHead, h('span', 'tag', [post.model + (post.llm ? ' · LLM' : ' · deterministic')])]),
      body
    ]), 'Postmortem ready');

    resolveBtn.addEventListener('click', function () {
      resolveBtn.disabled = true;
      setStatus('resolved');
      play(resolved, function () { postHead.focus({ preventScroll: true }); });
    });

    return { inc: inc, firing: firing, resolved: resolved, resolveBtn: resolveBtn, postHead: postHead };
  }

  // ---------- playback ----------

  function setStatus(s) {
    statusPill.textContent = s;
    statusPill.className = 'pill pill-' + s;
  }

  function reveal(node) {
    node.hidden = false;
    if (!reducedMotion.matches) node.classList.add('enter');
    if (node.dataset.say) announcer.textContent = node.dataset.say;
    feed.scrollTop = feed.scrollHeight;
  }

  function play(items, done) {
    clearTimeout(timer);
    if (reducedMotion.matches) {
      items.forEach(reveal);
      if (done) done();
      return;
    }
    var i = 0;
    (function next() {
      if (i >= items.length) {
        if (done) done();
        return;
      }
      reveal(items[i++]);
      timer = setTimeout(next, STEP_MS);
    })();
  }

  function load(name) {
    if (cache[name]) return Promise.resolve(cache[name]);
    return fetch('scenarios/' + name + '.json').then(function (r) {
      if (!r.ok) throw new Error('HTTP ' + r.status);
      return r.json();
    }).then(function (inc) {
      cache[name] = inc;
      return inc;
    });
  }

  function start() {
    var name = document.querySelector('input[name="scenario"]:checked').value;
    clearTimeout(timer);
    run = null;
    load(name).then(function (inc) {
      feed.textContent = '';
      run = build(inc);
      setStatus('firing');
      incidentId.textContent = 'incident ' + inc.id;
      restartBtn.disabled = false;
      skipBtn.disabled = false;
      play(run.firing, function () { run.resolveBtn.focus({ preventScroll: true }); });
    }).catch(function (err) {
      feed.textContent = '';
      feed.appendChild(h('p', 'feed-empty', ['Could not load the scenario (' + err.message + '). Serve the site over HTTP instead of opening the file directly.']));
    });
  }

  function skipToEnd() {
    if (!run) return;
    clearTimeout(timer);
    run.firing.concat(run.resolved).forEach(function (n) { n.hidden = false; });
    run.resolveBtn.disabled = true;
    setStatus('resolved');
    announcer.textContent = 'Skipped to the end: incident resolved, postmortem ready';
    run.postHead.focus({ preventScroll: true });
    feed.scrollTop = run.postHead.closest('.step').offsetTop - 16;
  }

  triggerBtn.addEventListener('click', start);
  restartBtn.addEventListener('click', start);
  skipBtn.addEventListener('click', skipToEnd);
})();
