import { useEffect } from 'react'
import { ExternalLink, X } from 'lucide-react'

/**
 * Same-origin DeepSeek login proxy.
 * The iframe loads /login, which proxies chat.deepseek.com under this origin and
 * injects a capture helper. After the user completes a normal web login (including
 * SMS / captcha / WAF), the helper posts back the captured identifier and stops
 * polling; no password is ever handled by this service.
 */
export default function BrowserLoginModal({ show, t, onClose, onCaptured }) {
    useEffect(() => {
        if (!show) return undefined
        const handleMessage = (event) => {
            if (event.origin !== window.location.origin) return
            if (event.data?.type === 'ds2api-login-captured') {
                onCaptured?.(event.data.identifier)
            }
        }
        window.addEventListener('message', handleMessage)
        return () => window.removeEventListener('message', handleMessage)
    }, [show, onCaptured])

    if (!show) return null

    return (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-sm p-4 animate-in fade-in">
            <div className="bg-card w-full max-w-3xl h-[85vh] rounded-xl border border-border shadow-2xl overflow-hidden flex flex-col animate-in zoom-in-95">
                <div className="p-4 border-b border-border flex justify-between items-center gap-3">
                    <div>
                        <h3 className="font-semibold">{t('accountManager.browserLoginTitle')}</h3>
                        <p className="text-xs text-muted-foreground mt-0.5">{t('accountManager.browserLoginDesc')}</p>
                    </div>
                    <div className="flex items-center gap-2">
                        <button
                            onClick={() => window.open('/login', '_blank', 'noopener,noreferrer')}
                            className="flex items-center gap-1 px-3 py-1.5 text-xs rounded-lg border border-border hover:bg-secondary transition-colors"
                        >
                            <ExternalLink className="w-3.5 h-3.5" />
                            {t('accountManager.browserLoginNewWindow')}
                        </button>
                        <button onClick={onClose} className="text-muted-foreground hover:text-foreground">
                            <X className="w-5 h-5" />
                        </button>
                    </div>
                </div>
                <div className="p-3 border-b border-border bg-muted/30 text-xs text-muted-foreground">
                    {t('accountManager.browserLoginHint')}
                </div>
                <iframe
                    src="/login"
                    title="DeepSeek Browser Login"
                    className="flex-1 w-full border-0 bg-white"
                    allow="clipboard-write"
                />
            </div>
        </div>
    )
}
