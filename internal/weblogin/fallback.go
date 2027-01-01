// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).

package weblogin

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"strings"
)

// isWafBlock reports whether an upstream response is a WAF/rate-limit block page
// rather than the actual DeepSeek sign-in page.
func isWafBlock(status int, headers http.Header, body []byte) bool {
	if status == http.StatusTooManyRequests {
		return true
	}
	if status != http.StatusForbidden && status != http.StatusServiceUnavailable {
		return false
	}
	if headers.Get("Block-Event-Id") != "" || headers.Get("Server") == "CW" {
		return true
	}
	text := string(body)
	return containsAny(text, "Request Blocked", "Rate Limit Reached", "block-event-id", "Verification", "captcha")
}

func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if len(n) > 0 && (len(s) >= len(n)) {
			for i := 0; i+len(n) <= len(s); i++ {
				if s[i:i+len(n)] == n {
					return true
				}
			}
		}
	}
	return false
}

// renderFallbackHTML serves a same-origin recovery page when chat.deepseek.com
// blocks this host's outbound IP. Users open the official sign-in page in their
// own browser, then either click the one-click bookmarklet (zero paste) or paste
// Authorization/Cookie into the auto-import form.
func renderFallbackHTML(w http.ResponseWriter, reason, state, bookmarkletSrc, directBase string) {
	srcJSON, _ := json.Marshal(bookmarkletSrc)
	baseJSON, _ := json.Marshal(strings.TrimRight(strings.TrimSpace(directBase), "/"))
	page := fallbackTemplate
	page = strings.ReplaceAll(page, "__REASON__", html.EscapeString(reason))
	page = strings.ReplaceAll(page, "__STATE__", html.EscapeString(state))
	page = strings.ReplaceAll(page, "__BOOKMARKLET_JSON__", string(srcJSON))
	page = strings.ReplaceAll(page, "__DIRECT_BASE_JSON__", string(baseJSON))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(page)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(page))
}

const fallbackTemplate = `<!DOCTYPE html>
<html lang="zh-CN"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>DeepSeek 网页登录 · 出口受限降级引导</title>
<style>
body{margin:0;padding:24px;font-family:system-ui,-apple-system,sans-serif;background:#0f1117;color:#e8eaed;line-height:1.6}
main{max-width:720px;margin:0 auto}
h1{font-size:20px;margin:0 0 8px}
.warn{background:#3a2a12;border:1px solid #8a5a1e;color:#ffdca8;border-radius:10px;padding:12px 14px;margin:14px 0;font-size:13px}
.card{background:#191c24;border:1px solid #2d323d;border-radius:12px;padding:16px;margin:14px 0}
button{background:#e8a33d;color:#151515;border:0;border-radius:8px;padding:9px 16px;font-weight:600;cursor:pointer;font-size:14px}
button.secondary{background:#2d323d;color:#e8eaed;margin-left:8px}
a.bm{display:inline-block;background:#1d4ed8;color:#fff;text-decoration:none;border-radius:8px;padding:9px 16px;font-weight:600;font-size:14px;cursor:grab}
textarea{width:100%;box-sizing:border-box;background:#0f1117;color:#e8eaed;border:1px solid #38404d;border-radius:8px;padding:10px;font-family:ui-monospace,monospace;font-size:12px;margin:6px 0}
label{display:block;font-size:13px;margin-top:10px;color:#aeb6c2}
.msg{font-size:13px;margin-top:10px;min-height:20px}
.ok{color:#7ee2a8}.err{color:#ff9c9c}
code{background:#0f1117;padding:1px 5px;border-radius:4px;font-size:12px}
a{color:#f0b45a}
</style></head><body><main>
<h1>DeepSeek 网页登录 · 自动降级引导</h1>
<p class="warn">官方登录页当前返回 <strong>__REASON__</strong>，说明本服务出口 IP 被上游 WAF 限制。可配置 <code>DS2API_LOGIN_PROXY</code>（支持逗号分隔多个出口自动切换）后刷新，或按下面两步在你自己的浏览器完成登录并自动导入（密码只在你与 DeepSeek 之间传输）。</p>
<div class="card">
  <div><strong>步骤 1</strong>：在浏览器打开官方登录页，按正常流程完成登录（含短信 / 图形二次验证）。</div>
  <div style="margin-top:10px"><button id="openOfficial">在新窗口打开 chat.deepseek.com</button></div>
</div>
<div class="card">
  <div><strong>步骤 2（推荐，零粘贴）</strong>：把下面这个一键回传书签存好，登录成功后在 DeepSeek 页面点一下它，token 与 Cookie 会自动回传并入池。</div>
  <div style="margin-top:10px">
    <a id="bmLink" class="bm" href="#" draggable="true">📌 DS2API 一键回传</a>
    <button class="secondary" id="copyBm">复制书签代码</button>
  </div>
  <div style="font-size:12px;color:#8b94a3;margin-top:8px">桌面：直接把蓝色按钮拖到书签栏；手机：点右上角菜单「添加到书签」，之后在 DeepSeek 页面从书签栏点它。回传链接一次性有效（10 分钟）。</div>
  <div class="msg" id="bmMsg"></div>
</div>
<div class="card">
  <div><strong>方式二（兜底）</strong>：若浏览器不允许书签脚本，可粘贴登录态自动解析导入：</div>
  <label>Authorization / Bearer / <code>localStorage.userToken</code> 内容</label>
  <textarea id="tok" rows="4" placeholder="粘贴 Authorization: Bearer eyJ... 或 DevTools → Application → Local Storage → userToken 的值"></textarea>
  <label>Cookie（可选，从 DevTools 请求头复制）</label>
  <textarea id="ck" rows="3" placeholder="cf_clearance=...; session=..."></textarea>
  <div style="margin-top:12px"><button id="submitBtn">自动解析并导入账号</button><button class="secondary" id="retryBtn">重试同源登录页</button></div>
  <div class="msg" id="msg"></div>
</div>
<p style="font-size:12px;color:#8b94a3">说明：token 通过同源 <code>POST /login/capture</code> 写入本机账号池，不会回显到响应；捕获的 Cookie（如 <code>cf_clearance</code>）会一并保存。</p>
</main>
<script>
(function(){
  var STATE = "__STATE__";
  var SRC = __BOOKMARKLET_JSON__;
  // 宿主 connection 层会 403 一切跨站请求，书签必须直连 ds2api 本机端口（同设备 loopback）
  var DIRECT = __DIRECT_BASE_JSON__;
  var base = DIRECT || location.origin;
  var endpoint = base + "/login/capture?state=" + encodeURIComponent(STATE);
  var code = SRC.replace("__DS2_ENDPOINT__", endpoint);
  var href = "javascript:" + encodeURIComponent(code);
  var bm = document.getElementById("bmLink");
  bm.href = href;
  bm.title = href;
  var bmMsg = document.getElementById("bmMsg");
  document.getElementById("copyBm").onclick = function(){
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(href).then(function(){ bmMsg.className="msg ok"; bmMsg.textContent="✓ 已复制，可粘贴到地址栏保存为书签"; },function(){ bmMsg.className="msg err"; bmMsg.textContent="复制失败，请长按蓝色按钮保存书签"; });
    } else { bmMsg.className="msg err"; bmMsg.textContent="请长按蓝色按钮保存书签"; }
  };
  var msg = document.getElementById("msg");
  document.getElementById("openOfficial").onclick = function(){ window.open('https://chat.deepseek.com/sign_in', '_blank', 'noopener,noreferrer'); };
  document.getElementById("retryBtn").onclick = function(){ location.reload(); };
  function dig(o, depth){
    if (depth > 5 || o == null) return '';
    if (typeof o === 'string') return o.length >= 24 ? o.trim() : '';
    if (typeof o !== 'object') return '';
    var keys = ['token','accessToken','access_token','jwt','value','data'];
    for (var i=0;i<keys.length;i++) if (Object.prototype.hasOwnProperty.call(o, keys[i])) {
      var r = dig(o[keys[i]], depth+1); if (r) return r;
    }
    if (Array.isArray(o)) { for (var j=0;j<o.length;j++){ var r2=dig(o[j],depth+1); if(r2) return r2; } return ''; }
    var ks = Object.keys(o);
    for (var k=0;k<ks.length;k++){ var r3=dig(o[ks[k]],depth+1); if(r3) return r3; }
    return '';
  }
  function parseToken(raw){
    var s = String(raw || '').trim();
    if (!s) return '';
    var m = s.match(/(?:Authorization\s*:\s*)?Bearer\s+([A-Za-z0-9._~+\/=-]{24,})/i);
    if (m) return m[1];
    if (s.charAt(0) === '{' || s.charAt(0) === '[') {
      try { var t = dig(JSON.parse(s), 0); if (t) return t; } catch(e){}
    }
    var bare = s.match(/[A-Za-z0-9._~+\/=-]{32,}/);
    return bare ? bare[0] : '';
  }
  function parseCookies(raw){
    return String(raw || '').trim().replace(/^Cookie\s*:\s*/i, '');
  }
  document.getElementById('submitBtn').onclick = function(){
    var token = parseToken(document.getElementById('tok').value);
    var cookies = parseCookies(document.getElementById('ck').value);
    if (!token) { msg.className='msg err'; msg.textContent='未识别到有效 token，请检查粘贴内容'; return; }
    msg.className='msg'; msg.textContent='正在校验并导入...';
    fetch('/login/capture?state=' + encodeURIComponent(STATE), {
      method:'POST', headers:{'Content-Type':'application/json'},
      body: JSON.stringify({token:token, cookies:cookies, name:'网页登录'})
    }).then(function(r){ return r.json(); }).then(function(d){
      if (d && d.success) {
        msg.className='msg ok';
        msg.textContent='✓ 已导入账号：' + (d.identifier || '成功');
        document.title = '✓ 已捕获登录态，可以关闭此页';
        try { if (window.parent && window.parent !== window) window.parent.postMessage({type:'ds2api-login-captured', identifier:d.identifier||''}, location.origin); } catch(e){}
      } else {
        msg.className='msg err';
        msg.textContent='导入失败：' + ((d && (d.detail || d.error)) || '未知错误');
      }
    }).catch(function(){ msg.className='msg err'; msg.textContent='导入失败：无法连接捕获接口'; });
  };
})();
</script></body></html>`
