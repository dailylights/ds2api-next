/*
 * SPDX-License-Identifier: MITNC-1.0
 * Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
 */
/*
 * DS2API browser-login capture helper (original implementation, MITNC-1.0).
 * Injected only into the same-origin /login proxy page so that a completed
 * DeepSeek web login can be recovered automatically without copy/paste.
 *
 * The official DeepSeek front-end pre-writes an anonymous/guest token into
 * localStorage before sign-in. Every candidate is therefore verified against
 * /api/v0/users/me first; only a token that resolves to a real user is
 * submitted, so the login dialog never closes on a guest session.
 */
(function () {
  'use strict';
  var seenToken = '';
  var failedToken = '';
  var failedAt = 0;
  var verifying = false;
  var verifyAttempts = 0;
  var reportedEmpty = false;
  var VERIFY_RETRY_MS = 60000;

  function isPlausibleToken(value) {
    if (typeof value !== 'string') return false;
    var v = value.trim();
    return v.length >= 32 && (/^eyJ[A-Za-z0-9_-]{8,}/.test(v) || /^[A-Za-z0-9._~+/=-]{32,}$/.test(v));
  }

  function extractToken(node, depth) {
    if (depth > 5 || node == null) return '';
    if (typeof node === 'string') return isPlausibleToken(node) ? node.trim() : '';
    if (typeof node !== 'object') return '';
    var preferred = ['token', 'accessToken', 'access_token', 'jwt', 'value', 'data'];
    for (var i = 0; i < preferred.length; i++) {
      var key = preferred[i];
      if (Object.prototype.hasOwnProperty.call(node, key)) {
        var found = extractToken(node[key], depth + 1);
        if (found) return found;
      }
    }
    if (Array.isArray(node)) {
      for (var j = 0; j < node.length; j++) {
        var item = extractToken(node[j], depth + 1);
        if (item) return item;
      }
      return '';
    }
    var keys = Object.keys(node);
    for (var k = 0; k < keys.length; k++) {
      var nested = extractToken(node[keys[k]], depth + 1);
      if (nested) return nested;
    }
    return '';
  }

  function readStorageValue(key) {
    try {
      var raw = window.localStorage.getItem(key);
      if (!raw) return '';
      var parsed = raw;
      try { parsed = JSON.parse(raw); } catch (e) { /* plain string */ }
      return extractToken(parsed, 0);
    } catch (e) {
      return '';
    }
  }

  function findCredential() {
    var prioritized = ['userToken', 'token', 'token_persist', 'token_restore', 'ds_token'];
    for (var i = 0; i < prioritized.length; i++) {
      var token = readStorageValue(prioritized[i]);
      if (token) return { token: token, key: prioritized[i] };
    }
    try {
      for (var j = 0; j < window.localStorage.length; j++) {
        var k = window.localStorage.key(j);
        if (!k || !/token|auth|session/i.test(k)) continue;
        var candidate = readStorageValue(k);
        if (candidate) return { token: candidate, key: k };
      }
    } catch (e) { /* ignore */ }
    return null;
  }

  function findDeviceId() {
    var uuidPattern = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/i;
    try {
      for (var i = 0; i < window.localStorage.length; i++) {
        var k = window.localStorage.key(i) || '';
        if (!/device|did|uuid|fingerprint/i.test(k)) continue;
        var match = (window.localStorage.getItem(k) || '').match(uuidPattern);
        if (match) return match[0];
      }
      for (var j = 0; j < window.localStorage.length; j++) {
        var key = window.localStorage.key(j) || '';
        var hit = (window.localStorage.getItem(key) || '').match(uuidPattern);
        if (hit) return hit[0];
      }
    } catch (e) { /* ignore */ }
    return '';
  }

  function findIdentity() {
    var emailPattern = /[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}/;
    var mobilePattern = /1[3-9]\d{9}/;
    try {
      for (var i = 0; i < window.localStorage.length; i++) {
        var k = window.localStorage.key(i) || '';
        if (!/user|account|profile|info/i.test(k)) continue;
        var text = window.localStorage.getItem(k) || '';
        var email = text.match(emailPattern);
        var mobile = text.match(mobilePattern);
        if (email || mobile) {
          return { email: email ? email[0] : '', mobile: mobile ? mobile[0] : '' };
        }
      }
    } catch (e) { /* ignore */ }
    return { email: '', mobile: '' };
  }

  function storageSummary() {
    var names = [];
    try {
      for (var i = 0; i < window.localStorage.length; i++) {
        var k = window.localStorage.key(i);
        if (k) names.push(k);
      }
    } catch (e) { return 'unavailable'; }
    return names.join(',');
  }

  function notifyParent(identifier) {
    try {
      if (window.parent && window.parent !== window) {
        window.parent.postMessage({ type: 'ds2api-login-captured', identifier: identifier || '', verified: true }, window.location.origin);
      }
    } catch (e) { /* ignore */ }
  }

  // 官方 app-kit 登录后会在 __appKit_userInfo 写入 {id: ...}；
  // 游客态只有 {id:null}。据此门控，游客态完全不发 /api/v0/users/me，
  // 避免预校验请求与登录流程争抢出口、触发上游 WAF 限流导致登录页报「网络异常」。
  function hasRealUserIdentity() {
    try {
      var raw = window.localStorage.getItem('__appKit_userInfo');
      if (raw) {
        var info = JSON.parse(raw);
        if (info && typeof info === 'object') {
          if (info.id != null && info.id !== '' && info.id !== 'null') return true;
          if (info.userId != null && info.userId !== '') return true;
          if (info.user_id != null && info.user_id !== '') return true;
          if (info.email || info.mobile) return true;
        }
      }
    } catch (e) { /* ignore */ }
    var identity = findIdentity();
    return !!(identity.email || identity.mobile);
  }

  // Verify the candidate token resolves to a real signed-in user. Guest tokens
  // (pre-written by the official front-end) fail this check and are skipped.
  function verifyToken(token, onDone) {
    fetch('/api/v0/users/me', {
      headers: { 'Authorization': 'Bearer ' + token, 'Accept': 'application/json' }
    }).then(function (res) {
      return res.json().then(function (body) { return { status: res.status, body: body }; });
    }).then(function (out) {
      var body = out.body;
      if (out.status === 429 || out.status === 403 || out.status === 503 || (body && body.egress_blocked)) {
        // WAF/rate-limit on the shared egress is not an auth failure: back off
        // instead of misreporting "not signed in" or hammering the exit.
        onDone({ ok: null, reason: 'egress blocked (HTTP ' + out.status + ')' });
        return;
      }
      var code = body && typeof body.code === 'number' ? body.code : -1;
      var data = body && body.data ? body.data : {};
      var bizCode = typeof data.biz_code === 'number' ? data.biz_code : -1;
      var user = data.biz_data && data.biz_data.user ? data.biz_data.user : null;
      var hasUser = user && (user.email || user.mobile || user.id || user.username || user.name);
      if (code === 0 && bizCode === 0 && hasUser) {
        onDone({ ok: true, email: user.email || '', mobile: user.mobile || '' });
      } else {
        onDone({ ok: false, reason: 'not signed in (code=' + code + ' biz=' + bizCode + ')' });
      }
    }).catch(function (err) {
      onDone({ ok: null, reason: 'verify unreachable: ' + (err && err.message ? err.message : 'error') });
    });
  }

  function submit(credential, verifiedIdentity) {
    var identity = findIdentity();
    var payload = {
      token: credential.token,
      cookies: document.cookie || '',
      device_id: findDeviceId(),
      user_agent: navigator.userAgent || '',
      name: '网页登录',
      email: (verifiedIdentity && verifiedIdentity.email) || identity.email,
      mobile: (verifiedIdentity && verifiedIdentity.mobile) || identity.mobile
    };
    fetch('/login/capture', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    }).then(function (res) {
      return res.json();
    }).then(function (body) {
      if (body && body.success) {
        document.title = '\u2713 已捕获登录态，可以关闭此页';
        notifyParent(body.identifier);
      } else {
        document.title = '登录态捕获失败：' + ((body && (body.detail || body.error)) || '未知错误');
        seenToken = '';
      }
    }).catch(function () {
      document.title = '登录态捕获失败：无法连接捕获接口';
      seenToken = '';
    });
  }

  function setWaiting(reason) {
    if (reason) document.title = '等待 DeepSeek 登录完成…（' + reason + '）';
    else document.title = '等待 DeepSeek 登录完成…';
  }

  setInterval(function () {
    var credential = findCredential();
    if (!credential) {
      if (!reportedEmpty) {
        reportedEmpty = true;
        setWaiting('');
        fetch('/login/debug', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ stage: 'waiting', keys: storageSummary() })
        }).catch(function () {});
      }
      return;
    }
    if (!hasRealUserIdentity()) {
      // 游客 token 阶段：零上游请求，等官方登录流程写入真实用户信息后再校验。
      failedToken = '';
      seenToken = '';
      setWaiting('当前为未登录状态');
      return;
    }
    if (credential.token === seenToken || verifying) return;
    // A token that already failed verification is not retried until it changes
    // (or the retry backoff elapses, in case the sign-in just finished).
    if (credential.token === failedToken && Date.now() - failedAt < VERIFY_RETRY_MS) return;
    verifying = true;
    seenToken = credential.token;
    verifyAttempts = 0;
    setWaiting('校验登录态中');
    var attempt = function () {
      // 重新读取当前 token：若 localStorage 已换成新 token（或被清除），放弃本次校验，
      // 避免把旧 token 的重试结果错误地提交（跨 token 竞态）。
      var current = findCredential();
      if (!current || current.token !== credential.token) {
        verifying = false;
        seenToken = '';
        return;
      }
      verifyToken(credential.token, function (result) {
        if (result.ok === true) {
          verifying = false;
          var latest = findCredential();
          if (!latest || latest.token !== credential.token) { seenToken = ''; return; }
          submit(credential, { email: result.email, mobile: result.mobile });
          return;
        }
        if (result.ok === false) {
          // Definitely not signed in (guest token): wait for the real login.
          verifying = false;
          failedToken = credential.token;
          failedAt = Date.now();
          seenToken = '';
          setWaiting('当前为未登录状态');
          return;
        }
        // Egress/WAF or network hiccup: retry sparingly, then back off.
        verifyAttempts += 1;
        if (verifyAttempts <= 2) {
          setTimeout(attempt, 5000);
          return;
        }
        verifying = false;
        failedToken = credential.token;
        failedAt = Date.now();
        seenToken = '';
        setWaiting('校验暂不可用，稍后自动重试');
      });
    };
    attempt();
  }, 1200);
})();
