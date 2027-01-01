/*
 * SPDX-License-Identifier: MITNC-1.0
 * Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
 */
/*
 * DS2API browser-login capture helper (original implementation, MITNC-1.0).
 * Injected only into the same-origin /login proxy page so that a completed
 * DeepSeek web login can be recovered automatically without copy/paste.
 */
(function () {
  'use strict';
  var seenToken = '';
  var reportedEmpty = false;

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
        window.parent.postMessage({ type: 'ds2api-login-captured', identifier: identifier || '' }, window.location.origin);
      }
    } catch (e) { /* ignore */ }
  }

  function submit(credential) {
    var identity = findIdentity();
    var payload = {
      token: credential.token,
      cookies: document.cookie || '',
      device_id: findDeviceId(),
      user_agent: navigator.userAgent || '',
      name: '网页登录',
      email: identity.email,
      mobile: identity.mobile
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
      }
    }).catch(function () {
      document.title = '登录态捕获失败：无法连接捕获接口';
    });
  }

  setInterval(function () {
    var credential = findCredential();
    if (!credential) {
      if (!reportedEmpty) {
        reportedEmpty = true;
        fetch('/login/debug', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ stage: 'waiting', keys: storageSummary() })
        }).catch(function () {});
      }
      return;
    }
    if (credential.token === seenToken) return;
    seenToken = credential.token;
    submit(credential);
  }, 1200);
})();
