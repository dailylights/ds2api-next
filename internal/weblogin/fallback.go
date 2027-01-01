// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).

package weblogin

import (
	"fmt"
	"html"
	"net/http"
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
// blocks this host's outbound IP. Users can still open the official sign-in page
// in their own browser and paste the resulting token/cookie for auto-import.
func renderFallbackHTML(w http.ResponseWriter, status int, reason string) {
	reason = html.EscapeString(reason)
	page := fmt.Sprintf(`<!DOCTYPE html>
<html lang="zh-CN"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>DeepSeek 网页登录 · 出口受限降级引导</title>
<style>
body{margin:0;padding:24px;font-family:system-ui,-apple-system,sans-serif;background:#0f1117;color:#e8eaed;line-height:1.6}
main{max-width:680px;margin:0 auto}
h1{font-size:20px;margin:0 0 8px}
.warn{background:#3a2a12;border:1px solid #8a5a1e;color:#ffdca8;border-radius:10px;padding:12px 14px;margin:14px 0;font-size:13px}
.card{background:#191c24;border:1px solid #2d323d;border-radius:12px;padding:16px;margin:14px 0}
button{background:#e8a33d;color:#151515;border:0;border-radius:8px;padding:9px 16px;font-weight:600;cursor:pointer;font-size:14px}
button.secondary{background:#2d323d;color:#e8eaed;margin-left:8px}
textarea{width:100%%;box-sizing:border-box;background:#0f1117;color:#e8eaed;border:1px solid #38404d;border-radius:8px;padding:10px;font-family:ui-monospace,monospace;font-size:12px;margin:6px 0}
label{display:block;font-size:13px;margin-top:10px;color:#aeb6c2}
.msg{font-size:13px;margin-top:10px;min-height:20px}
.ok{color:#7ee2a8}.err{color:#ff9c9c}
code{background:#0f1117;padding:1px 5px;border-radius:4px;font-size:12px}
a{color:#f0b45a}
</style></head><body><main>
<h1>DeepSeek 网页登录 · 自动降级引导</h1>
<p class="warn">官方登录页当前返回 <strong>%s</strong>，通常是本服务出口 IP 被 DeepSeek 上游 WAF 限制。可换网络、配置 <code>DS2API_LOGIN_PROXY</code> 代理出口后刷新，或按下面两步手动完成登录并自动导入（密码只在你与 DeepSeek 之间传输）。</p>
<div class="card">
  <div><strong>步骤 1</strong>：在浏览器打开官方登录页，按正常流程完成登录（含短信 / 图形二次验证）。</div>
  <div style="margin-top:10px"><button id="openOfficial">在新窗口打开 chat.deepseek.com</button></div>
</div>
<div class="card">
  <div><strong>步骤 2</strong>：登录成功后任选一种方式粘贴，点「自动解析并导入」：</div>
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
  var msg = document.getElementById('msg');
  document.getElementById('openOfficial').onclick = function(){ window.open('https://chat.deepseek.com/sign_in', '_blank', 'noopener,noreferrer'); };
  document.getElementById('retryBtn').onclick = function(){ location.reload(); };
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
    var s = String(raw || '').trim().replace(/^Cookie\s*:\s*/i, '');
    return s;
  }
  document.getElementById('submitBtn').onclick = function(){
    var token = parseToken(document.getElementById('tok').value);
    var cookies = parseCookies(document.getElementById('ck').value);
    if (!token) { msg.className='msg err'; msg.textContent='未识别到有效 token，请检查粘贴内容'; return; }
    msg.className='msg'; msg.textContent='正在校验并导入...';
    fetch('/login/capture', {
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
</script></body></html>`, reason)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(page)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(page))
}
