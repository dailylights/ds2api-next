/*
 * SPDX-License-Identifier: MITNC-1.0
 * Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
 * Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).
 */

import { useState, useEffect } from 'react'
import { Activity, AlertTriangle, Timer, BarChart3 } from 'lucide-react'

// 轻量用量统计卡片：轮询 /admin/stats 展示请求量、错误率与延迟分布
export default function StatsCards({ apiFetch, t }) {
    const [snap, setSnap] = useState(null)

    useEffect(() => {
        let alive = true
        const load = async () => {
            try {
                const res = await apiFetch('/admin/stats')
                if (!res.ok) return
                const data = await res.json()
                if (alive) setSnap(data)
            } catch (_e) { /* 忽略轮询失败 */ }
        }
        load()
        const timer = setInterval(load, 10000)
        return () => { alive = false; clearInterval(timer) }
    }, [apiFetch])

    if (!snap) return null
    const total = snap.total || 0
    const errors = snap.errors || 0
    const errRate = total > 0 ? ((errors / total) * 100).toFixed(1) : '0.0'
    const interval = snap.interval || {}
    const topRoutes = [...(snap.routes || [])].sort((a, b) => (b.count || 0) - (a.count || 0)).slice(0, 3)

    const card = (icon, label, value, sub, tone) => (
        <div className="bg-card border border-border rounded-xl p-4 flex items-center gap-3">
            <div className={`w-9 h-9 rounded-lg flex items-center justify-center shrink-0 ${tone}`}>{icon}</div>
            <div className="min-w-0">
                <div className="text-xs text-muted-foreground">{label}</div>
                <div className="text-lg font-semibold leading-tight truncate">{value}</div>
                {sub && <div className="text-[10px] text-muted-foreground truncate">{sub}</div>}
            </div>
        </div>
    )

    return (
        <div className="space-y-3">
            <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
                {card(<Activity className="w-4 h-4 text-blue-500" />, t('stats.totalRequests'), total.toLocaleString(), t('stats.uptime', { sec: snap.uptime_sec || 0 }), 'bg-blue-500/10')}
                {card(<AlertTriangle className="w-4 h-4 text-red-500" />, t('stats.errors'), errors.toLocaleString(), t('stats.errorRate', { rate: errRate }), 'bg-red-500/10')}
                {card(<Timer className="w-4 h-4 text-emerald-500" />, t('stats.avgLatency'), `${snap.avg_ms || 0} ms`, t('stats.maxLatency', { ms: snap.max_ms || 0 }), 'bg-emerald-500/10')}
                {card(<BarChart3 className="w-4 h-4 text-amber-500" />, t('stats.intervalRequests'), (interval.requests || 0).toLocaleString(), t('stats.intervalErrors', { n: interval.errors || 0 }), 'bg-amber-500/10')}
            </div>
            {topRoutes.length > 0 && (
                <div className="bg-card border border-border rounded-xl px-4 py-3 flex flex-wrap gap-x-6 gap-y-1 text-xs text-muted-foreground">
                    {topRoutes.map(r => (
                        <span key={r.route} className="font-mono">
                            {r.route}: <span className="text-foreground font-semibold">{(r.count || 0).toLocaleString()}</span>
                            {r.errors > 0 && <span className="text-red-500"> ({r.errors} err)</span>}
                        </span>
                    ))}
                </div>
            )}
        </div>
    )
}
