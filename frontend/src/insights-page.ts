// Author: Santosh Tripathee
// Sync Insights shows outgoing transfers, verified receipts, and conflict checks.

import { GetConflictMetrics, GetReceiveMetrics, GetSyncMetrics } from '../wailsjs/go/main/App';
import { Activity, ArrowLeft, RefreshCw, createLucideIcon } from './icons';

import './insights-page.css';

// One row of sync_metrics.csv, as insights.go sends it.
interface SyncRow {
    time: string;
    file: string;
    mode: string;
    fileSizeBytes: number;
    chunkSizeBytes: number;
    totalChunks: number;
    chunksSent: number;
    chunkBytesSent: number;
    metadataBytes: number;
    totalBytesSent: number;
    prepareMs: number;
    transferMs: number;
    totalMs: number;
    cpuMs: number;
    chunkStorageBytes: number;
    outcome: string;
}

// One row of conflict_metrics.csv.
interface ConflictRow {
    time: string;
    file: string;
    fileSizeBytes: number;
    decision: string;
    detectionMs: number;
}

// One verified receipt from the local receive log.
interface ReceiveRow {
    time: string;
    file: string;
    mode: string;
    fileSizeBytes: number;
    chunkSizeBytes: number;
    totalChunks: number;
    chunksReceived: number;
    bytesReceived: number;
}

type InsightsView = 'sent' | 'received';

// the chunk sizes we always show in the comparison, even before they are tested
const standardChunkSizes = [1024, 4096, 16384, 65536, 262144];
// the chunk tile chart shows at most this many tiles, bigger files group chunks per tile
const maxTiles = 512;

let navButton: HTMLButtonElement | null = null;
let pageEl: HTMLDivElement | null = null;
let syncRows: SyncRow[] = [];
let conflictRows: ConflictRow[] = [];
let currentView: InsightsView = 'sent';
let receiveRows: ReceiveRow[] = [];
const selectedFiles: Record<InsightsView, string> = { sent: '', received: '' };
let metricsErrors: string[] = [];
let countFrame = 0;

const bindingsAvailable = () => Boolean((window as { go?: unknown }).go);

// Called from setupArchivePanel, so main-window.ts doesn't need any change.
export function setupInsightsPage() {
    // put the Sync Insights button right under Archive, using the same sidebar style
    const archiveButton = document.querySelector<HTMLButtonElement>('#archive-button');
    if (!archiveButton || document.getElementById('insights-button')) return;
    navButton = document.createElement('button');
    navButton.id = 'insights-button';
    navButton.type = 'button';
    navButton.className = 'sidebar-action';
    const iconSlot = document.createElement('span');
    iconSlot.className = 'nav-icon-slot';
    iconSlot.appendChild(createLucideIcon(Activity, { size: 16 }));
    const label = document.createElement('span');
    label.textContent = 'Sync Insights';
    navButton.append(iconSlot, label);
    archiveButton.insertAdjacentElement('afterend', navButton);
    navButton.addEventListener('click', () => { void openInsights(); });

    pageEl = document.createElement('div');
    pageEl.id = 'insights-page';
    pageEl.className = 'insights-page';
    pageEl.hidden = true;
    document.body.appendChild(pageEl);

    // the other sidebar buttons take you away from Insights
    for (const otherID of ['sync-dashboard-tab', 'connections-tab', 'conflicts-button', 'archive-button', 'settings-button']) {
        document.getElementById(otherID)?.addEventListener('click', closeInsights);
    }
    // Esc goes back to the workspace, same as Settings
    document.addEventListener('keydown', (keyEvent) => {
        if (keyEvent.key === 'Escape' && pageEl && !pageEl.hidden) closeInsights();
    });
}

async function openInsights() {
    if (!pageEl) return;
    pageEl.hidden = false;
    document.body.classList.add('insights-open');
    navButton?.classList.add('insights-nav-open');
    navButton?.setAttribute('aria-current', 'page');
    await loadMetrics();
    renderPage();
}

function closeInsights() {
    if (!pageEl || pageEl.hidden) return;
    pageEl.hidden = true;
    document.body.classList.remove('insights-open');
    cancelAnimationFrame(countFrame);
    navButton?.classList.remove('insights-nav-open');
    navButton?.removeAttribute('aria-current');
}

// Load each log independently so an unreadable log doesn't hide the other data.
async function loadMetrics() {
    metricsErrors = [];
    if (!bindingsAvailable()) {
        syncRows = [];
        receiveRows = [];
        conflictRows = [];
        return;
    }

    const [sent, received, conflicts] = await Promise.allSettled([
        GetSyncMetrics(),
        GetReceiveMetrics(),
        GetConflictMetrics(),
    ]);
    syncRows = sent.status === 'fulfilled' ? sent.value ?? [] : [];
    receiveRows = received.status === 'fulfilled' ? received.value ?? [] : [];
    conflictRows = conflicts.status === 'fulfilled' ? conflicts.value ?? [] : [];
    if (sent.status === 'rejected') metricsErrors.push('sent transfers');
    if (received.status === 'rejected') metricsErrors.push('received transfers');
    if (conflicts.status === 'rejected') metricsErrors.push('conflict checks');
}

// file names come from disk, so escape them before they go into HTML
function escapeText(text: string): string {
    return text.replace(/[&<>"']/g, (character) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[character] as string));
}

function formatBytes(byteCount: number): string {
    if (byteCount < 1024) return `${Math.round(byteCount)} B`;
    if (byteCount < 1024 * 1024) return `${(byteCount / 1024).toFixed(1)} KB`;
    return `${(byteCount / (1024 * 1024)).toFixed(2)} MB`;
}

function formatChunkSize(byteCount: number): string {
    return byteCount >= 1024 ? `${byteCount / 1024} KiB` : `${byteCount} B`;
}

function formatTime(timeText: string): string {
    const parsedTime = new Date(timeText);
    if (Number.isNaN(parsedTime.getTime())) return timeText;
    return parsedTime.toLocaleString(undefined, { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });
}

// what a whole-file send of the same file costs: the file plus its metadata
function wholeFileBytes(row: SyncRow): number {
    return row.fileSizeBytes + row.metadataBytes;
}

function savedPercent(row: SyncRow): number {
    const wholeBytes = wholeFileBytes(row);
    if (wholeBytes <= 0) return 0;
    return Math.max(0, (1 - row.totalBytesSent / wholeBytes) * 100);
}

// chunk syncs that finished (whole-file sends and failed ones are left out)
function chunkSyncs(): SyncRow[] {
    return syncRows.filter((row) => row.mode === 'incremental' && row.outcome === 'synced');
}

// List each file once, starting with its newest entry.
function fileNamesByRecency(rows: { time: string; file: string }[]): string[] {
    const newestFirst = [...rows].reverse().sort((first, second) => Date.parse(second.time) - Date.parse(first.time));
    return [...new Set(newestFirst.map((row) => row.file).filter(Boolean))];
}

function latestWholeFileSend(fileName: string): SyncRow | undefined {
    const matchingRows = syncRows.filter((row) => row.mode === 'whole-file' && row.outcome === 'synced' && row.file === fileName);
    return matchingRows[matchingRows.length - 1];
}

// ring arc: --dash is what the circle grows to when the page plays
function ring(radius: number, strokeWidth: number, fraction: number, gradientID: string, size: number): string {
    const circumference = 2 * Math.PI * radius;
    const arcLength = circumference * Math.min(Math.max(fraction, 0), 1);
    const center = size / 2;
    return `
        <circle cx="${center}" cy="${center}" r="${radius}" fill="none" class="ins-ring-track" stroke-width="${strokeWidth}"></circle>
        <circle cx="${center}" cy="${center}" r="${radius}" fill="none" stroke="url(#${gradientID})" stroke-width="${strokeWidth}" stroke-linecap="round"
            class="ins-ring-arc" style="--dash: ${arcLength.toFixed(1)} ${circumference.toFixed(1)}; --empty: 0 ${circumference.toFixed(1)}" transform="rotate(-90 ${center} ${center})"></circle>`;
}

function gradient(gradientID: string, fromColor: string, toColor: string): string {
    return `<defs><linearGradient id="${gradientID}" x1="0" y1="0" x2="1" y2="1"><stop offset="0%" stop-color="${fromColor}"></stop><stop offset="100%" stop-color="${toColor}"></stop></linearGradient></defs>`;
}

// a number that counts up from 0 when the page plays
function countUp(value: number, decimals: number, suffix = ''): string {
    return `<span data-count="${value}" data-decimals="${decimals}" data-suffix="${escapeText(suffix)}">0${escapeText(suffix)}</span>`;
}

// card A: the big ring with how much data chunk sync saved
function dataSavedCard(row: SyncRow): string {
    const saved = savedPercent(row);
    const wholeBytes = wholeFileBytes(row);
    const sentShare = wholeBytes > 0 ? Math.max(row.totalBytesSent / wholeBytes * 100, 1.5) : 0;
    return `
        <section class="ins-card ins-span-3 ins-tint-blue" style="--i: 0">
            <div class="ins-card-head"><span>Data saved</span><span class="ins-pill ins-pill-blue">vs whole file</span></div>
            <div class="ins-ring-box">
                <svg width="112" height="112" viewBox="0 0 128 128" role="img" aria-label="Data saved">${gradient('insRingSaved', '#2563eb', '#e11d48')}${ring(54, 13, saved / 100, 'insRingSaved', 128)}</svg>
                <div class="ins-ring-label"><strong>${countUp(saved, 1, '%')}</strong><small>less data</small></div>
            </div>
            <div class="ins-bars">
                <div class="ins-bar-row"><span>Chunk sync</span><b class="ins-blue">${formatBytes(row.totalBytesSent)}</b></div>
                <div class="ins-bar-track"><div class="ins-bar-fill ins-fill-blue" style="--w: ${sentShare.toFixed(1)}%"></div></div>
                <div class="ins-bar-row"><span>Whole file</span><b class="ins-red">${formatBytes(wholeBytes)}</b></div>
                <div class="ins-bar-track"><div class="ins-bar-fill ins-fill-red" style="--w: 100%"></div></div>
            </div>
        </section>`;
}

// card B: one tile per chunk, the sent ones light up
function chunkTilesCard(row: SyncRow): string {
    const chunksPerTile = Math.max(1, Math.ceil(row.totalChunks / maxTiles));
    const tileCount = Math.ceil(row.totalChunks / chunksPerTile);
    const sentTiles = row.chunksSent > 0 ? Math.max(1, Math.round(row.chunksSent / chunksPerTile)) : 0;
    const tiles: string[] = [];
    for (let tileIndex = 0; tileIndex < tileCount; tileIndex++) {
        const isSent = tileIndex < sentTiles;
        const delay = isSent ? 900 + tileIndex * Math.min(12, 700 / Math.max(sentTiles, 1)) : tileIndex * (800 / tileCount);
        tiles.push(`<i class="ins-tile${isSent ? ' ins-tile-sent' : ''}" style="--d: ${Math.round(delay)}ms"></i>`);
    }
    const tileNote = chunksPerTile > 1 ? `1 tile = ${chunksPerTile} chunks` : '1 tile = 1 chunk';
    return `
        <section class="ins-card ins-span-5 ins-tint-indigo" style="--i: 1">
            <div class="ins-card-head"><span>Chunks sent <small>· ${tileNote} of ${formatChunkSize(row.chunkSizeBytes)}</small></span>
                <span class="ins-legend"><i class="ins-key"></i>Skipped<i class="ins-key ins-key-sent"></i>Sent</span></div>
            <div class="ins-tiles-box"><div class="ins-tiles">${tiles.join('')}</div></div>
            <div class="ins-stat-row">
                <div class="ins-stat ins-stat-blue"><strong>${countUp(row.chunksSent, 0)}</strong><span>sent</span></div>
                <div class="ins-stat ins-stat-indigo"><strong>${countUp(Math.max(row.totalChunks - row.chunksSent, 0), 0)}</strong><span>skipped</span></div>
                <div class="ins-stat ins-stat-red"><strong>${countUp(row.totalChunks, 0)}</strong><span>total</span></div>
            </div>
        </section>`;
}

// card C: three donuts, each a share of the file
function shareCard(row: SyncRow): string {
    const wholeBytes = wholeFileBytes(row);
    const donuts = [
        { label: 'Chunks sent', share: row.totalChunks > 0 ? row.chunksSent / row.totalChunks : 0, id: 'insDonutA', from: '#2563eb', to: '#1d4ed8' },
        { label: 'Data sent', share: wholeBytes > 0 ? row.totalBytesSent / wholeBytes : 0, id: 'insDonutB', from: '#e11d48', to: '#be123c' },
        { label: 'Metadata', share: row.fileSizeBytes > 0 ? row.metadataBytes / row.fileSizeBytes : 0, id: 'insDonutC', from: '#9333ea', to: '#4f46e5' },
    ];
    const donutHTML = donuts.map((donut) => `
        <div class="ins-donut">
            <div class="ins-donut-ring">
                <svg width="92" height="92" viewBox="0 0 92 92" role="img" aria-label="${donut.label}">${gradient(donut.id, donut.from, donut.to)}${ring(36, 9, Math.max(donut.share, 0.012), donut.id, 92)}</svg>
                <strong>${countUp(donut.share * 100, donut.share < 0.1 ? 1 : 0, '%')}</strong>
            </div>
            <span>${donut.label}</span>
        </div>`).join('');
    return `
        <section class="ins-card ins-span-4 ins-tint-red" style="--i: 2">
            <div class="ins-card-head"><span>Share of the file</span></div>
            <div class="ins-donuts">${donutHTML}</div>
        </section>`;
}

// card D: line chart of data saved for the last 8 chunk syncs (any file)
function historyCard(): string {
    const recentRows = chunkSyncs().slice(-8);
    if (recentRows.length < 2) {
        return `<section class="ins-card ins-span-5 ins-tint-purple" style="--i: 3"><div class="ins-card-head"><span>Data saved · recent syncs</span></div><p class="ins-empty">Sync a few more files to see the trend here.</p></section>`;
    }
    const lastIndex = recentRows.length - 1;
    const points = recentRows.map((row, rowIndex) => ({ x: rowIndex / lastIndex * 400, y: 100 - savedPercent(row), row }));
    const linePath = points.map((point, pointIndex) => `${pointIndex === 0 ? 'M' : 'L'} ${point.x.toFixed(1)} ${point.y.toFixed(1)}`).join(' ');
    const areaPath = `${linePath} L 400 100 L 0 100 Z`;
    // highlight the newest point of the file picked at the top
    const selectedIndex = recentRows.map((row) => row.file).lastIndexOf(selectedFiles.sent);
    const dots = points.map((point, pointIndex) => {
        const isSelected = pointIndex === selectedIndex;
        return `<i class="ins-dot${isSelected ? ' ins-dot-on' : ''}" style="left: ${(point.x / 4).toFixed(2)}%; top: ${point.y.toFixed(1)}%; --d: ${Math.round(300 + pointIndex * 150)}ms" title="${escapeText(point.row.file)}: ${savedPercent(point.row).toFixed(1)}%"></i>`;
    }).join('');
    const ticks = recentRows.map((row) => `<span title="${escapeText(row.file)}">${escapeText(shortName(row.file))}</span>`).join('');
    return `
        <section class="ins-card ins-span-5 ins-tint-purple" style="--i: 3">
            <div class="ins-card-head"><span>Data saved · last ${recentRows.length} syncs</span><small>${formatTime(recentRows[lastIndex].time)}</small></div>
            <div class="ins-chart">
                <div class="ins-axis"><span>100%</span><span>50%</span><span>0%</span></div>
                <div class="ins-plot-col">
                    <div class="ins-plot">
                        <svg viewBox="0 0 400 100" preserveAspectRatio="none" role="img" aria-label="Data saved in recent syncs">
                            <defs>
                                <linearGradient id="insLine" x1="0" y1="0" x2="1" y2="0"><stop offset="0%" stop-color="#2563eb"></stop><stop offset="55%" stop-color="#9333ea"></stop><stop offset="100%" stop-color="#e11d48"></stop></linearGradient>
                                <linearGradient id="insArea" x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stop-color="#e11d48" stop-opacity="0.45"></stop><stop offset="100%" stop-color="#4f46e5" stop-opacity="0"></stop></linearGradient>
                            </defs>
                            <path class="ins-area" d="${areaPath}" fill="url(#insArea)"></path>
                            <path class="ins-line" d="${linePath}" fill="none" stroke="url(#insLine)" stroke-width="3" vector-effect="non-scaling-stroke" stroke-linecap="round" stroke-linejoin="round"></path>
                        </svg>
                        ${dots}
                    </div>
                    <div class="ins-ticks">${ticks}</div>
                </div>
            </div>
        </section>`;
}

function shortName(fileName: string): string {
    const baseName = fileName.split('/').pop() ?? fileName;
    return baseName.length > 12 ? `${baseName.slice(0, 11)}…` : baseName;
}

// card E: where the time went, next to a whole-file send of the same file
function timeCard(row: SyncRow): string {
    const wholeSend = row.mode === 'incremental' ? latestWholeFileSend(row.file) : undefined;
    const capsules = [
        { label: 'Prepare', ms: row.prepareMs, kind: 'blue' },
        { label: 'Transfer', ms: row.transferMs, kind: 'blue' },
        { label: 'Total', ms: row.totalMs, kind: 'indigo' },
    ];
    if (wholeSend) capsules.push({ label: 'Whole file', ms: wholeSend.totalMs, kind: 'red' });
    const tallest = Math.max(...capsules.map((capsule) => capsule.ms), 1);
    const capsuleHTML = capsules.map((capsule, capsuleIndex) => `
        <div class="ins-capsule">
            <span class="ins-capsule-value">${countUp(capsule.ms, 0, ' ms')}</span>
            <div class="ins-capsule-bar ins-cap-${capsule.kind}" style="--h: ${Math.max(capsule.ms / tallest * 100, 4).toFixed(1)}%; --d: ${capsuleIndex * 120}ms"></div>
            <span class="ins-capsule-label">${capsule.label}</span>
        </div>`).join('');
    return `
        <section class="ins-card ins-span-4 ins-tint-blue" style="--i: 4">
            <div class="ins-card-head"><span>Sync time</span><small>${row.mode === 'whole-file' ? 'Whole-file transfer' : wholeSend ? 'chunk sync vs whole file' : 'no whole-file send of this file yet'}</small></div>
            <div class="ins-capsules">${capsuleHTML}</div>
        </section>`;
}

// card F: metadata, chunk size, CPU and disk
function detailsCard(row: SyncRow): string {
    const details = [
        { label: 'Metadata', value: countUp(row.metadataBytes, 0, ' B'), kind: 'purple' },
        { label: 'Chunk size', value: escapeText(formatChunkSize(row.chunkSizeBytes)), kind: 'blue' },
        { label: 'CPU time', value: countUp(row.cpuMs, row.cpuMs < 100 ? 1 : 0, ' ms'), kind: 'red' },
        { label: 'Disk used by chunks', value: countUp(row.chunkStorageBytes / (1024 * 1024), 1, ' MB'), kind: 'green' },
    ];
    const detailHTML = details.map((detail) => `
        <div class="ins-detail"><i class="ins-detail-dot ins-dot-${detail.kind}"></i><span>${detail.label}</span><strong>${detail.value}</strong></div>`).join('');
    return `
        <section class="ins-card ins-span-3 ins-tint-teal" style="--i: 5">
            <div class="ins-card-head"><span>Sync details</span></div>
            <div class="ins-details">${detailHTML}</div>
        </section>`;
}

// Show the latest recorded conflict decision for the selected incoming file.
function conflictCheckCard(fileName: string): string {
    const latestCheck = conflictRows.findLast((row) => row.file === fileName);
    if (!latestCheck) return '';

    const verdicts: Record<string, string> = {
        'conflict': 'FileSync found different versions and flagged a conflict.',
        'accept-remote': 'The conflict check allowed the incoming version.',
        'in-sync': 'The local and incoming versions matched.',
        'keep-local': 'The conflict check kept the local version.',
    };
    return `
        <section class="ins-card ins-span-5 ins-tint-green">
            <div class="ins-card-head"><span>Latest conflict check</span><small>${escapeText(formatTime(latestCheck.time))}</small></div>
            <div class="ins-check-side">
                <div class="ins-stopwatch"><span>Check time</span><strong>${countUp(latestCheck.detectionMs, 3)}<small> ms</small></strong></div>
                <div class="ins-verdict ${latestCheck.decision === 'conflict' ? 'ins-verdict-red' : 'ins-verdict-green'}"><span>${escapeText(verdicts[latestCheck.decision] ?? latestCheck.decision)}</span></div>
            </div>
        </section>`;
}

// card H: the same syncs grouped by chunk size
function chunkSizeCard(): string {
    const groups = new Map<number, SyncRow[]>();
    for (const row of chunkSyncs()) {
        if (row.chunkSizeBytes <= 0) continue;
        groups.set(row.chunkSizeBytes, [...(groups.get(row.chunkSizeBytes) ?? []), row]);
    }
    const sizes = [...new Set([...standardChunkSizes, ...groups.keys()])].sort((first, second) => first - second);
    const rowsHTML = sizes.map((chunkSize, sizeIndex) => {
        const sizeRows = groups.get(chunkSize);
        if (!sizeRows) {
            return `<div class="ins-size-row"><span>${formatChunkSize(chunkSize)}</span><div class="ins-size-track ins-size-pending"></div><b class="ins-muted">not run</b></div>`;
        }
        // add up all bytes first, so tiny files don't throw off the percentages
        const bytesSent = sizeRows.reduce((total, row) => total + row.totalBytesSent, 0);
        const wholeBytes = sizeRows.reduce((total, row) => total + wholeFileBytes(row), 0);
        const fileBytes = sizeRows.reduce((total, row) => total + row.fileSizeBytes, 0);
        const metadataBytes = sizeRows.reduce((total, row) => total + row.metadataBytes, 0);
        const averageSaved = wholeBytes > 0 ? Math.max(0, (1 - bytesSent / wholeBytes) * 100) : 0;
        const averageMetadata = fileBytes > 0 ? metadataBytes / fileBytes * 100 : 0;
        return `<div class="ins-size-row" title="${sizeRows.length} syncs · metadata ${averageMetadata.toFixed(1)}% of the file"><span>${formatChunkSize(chunkSize)}</span>
            <div class="ins-size-track"><div class="ins-size-fill ${sizeIndex % 2 ? 'ins-fill-red' : 'ins-fill-blue'}" style="--w: ${Math.max(averageSaved, 2).toFixed(1)}%; --d: ${sizeIndex * 120}ms"></div></div>
            <b>${averageSaved.toFixed(0)}% · ${averageMetadata.toFixed(1)}%</b></div>`;
    }).join('');
    return `
        <section class="ins-card ins-span-4 ins-tint-purple" style="--i: 7">
            <div class="ins-card-head"><span>Chunk size comparison</span><small>avg saved · metadata</small></div>
            <div class="ins-sizes">${rowsHTML}</div>
        </section>`;
}

// Summarize the conflict checks recorded on this device.
function conflictSummaryCard(): string {
    const totalChecks = conflictRows.length;
    const conflictCount = conflictRows.filter((row) => row.decision === 'conflict').length;
    const averageMs = totalChecks ? conflictRows.reduce((total, row) => total + row.detectionMs, 0) / totalChecks : 0;
    const slowestMs = totalChecks ? Math.max(...conflictRows.map((row) => row.detectionMs)) : 0;
    return `
        <section class="ins-card ins-span-3 ins-tint-green" style="--i: 8">
            <div class="ins-card-head"><span>Conflict checks</span></div>
            <div class="ins-summary">
                <div class="ins-ring-box ins-ring-small">
                    <svg width="100" height="100" viewBox="0 0 104 104" role="img" aria-label="Conflicts among incoming transfer checks">${gradient('insRingConflict', '#e11d48', '#9333ea')}${ring(42, 11, totalChecks ? conflictCount / totalChecks : 0, 'insRingConflict', 104)}</svg>
                    <div class="ins-ring-label"><strong>${countUp(conflictCount, 0)}</strong><small>of ${totalChecks}</small></div>
                </div>
                <div class="ins-summary-text">
                    <span>conflicts</span>
                    <div><small>Average check</small><b>${countUp(averageMs, 3, ' ms')}</b></div>
                    <div><small>Slowest check</small><b>${countUp(slowestMs, 3, ' ms')}</b></div>
                </div>
            </div>
        </section>`;
}

// Label full-file payloads separately from incremental chunk transfers.
function transferStatsCard(row: SyncRow | ReceiveRow): string {
    const sent = 'chunkBytesSent' in row;
    const wholeFile = row.mode === 'whole-file';
    const failed = sent && row.outcome === 'failed';
    const byteCount = sent ? row.chunkBytesSent : row.bytesReceived;
    const transferredChunks = sent ? row.chunksSent : row.chunksReceived;
    const statusLabels: Record<string, string> = {
        synced: 'Verified on peer',
        conflict: 'Conflict on peer',
        'keep-local': 'Peer kept its copy',
        failed: 'Transfer failed',
    };
    const status = sent ? statusLabels[row.outcome] ?? row.outcome : 'Verified on this device';
    const stats = [
        { label: sent ? 'Payload sent' : 'Payload received', value: failed ? 'Unavailable' : formatBytes(byteCount) },
        wholeFile
            ? { label: 'Chunks in file', value: row.totalChunks.toLocaleString() }
            : { label: sent ? 'Chunks sent' : 'Chunks received', value: failed ? 'Unavailable' : `${transferredChunks.toLocaleString()} of ${row.totalChunks.toLocaleString()}` },
        { label: 'File size', value: formatBytes(row.fileSizeBytes) },
        { label: 'Chunk size', value: formatChunkSize(row.chunkSizeBytes) },
    ];
    return `
        <section class="ins-card ins-span-4 ${sent ? 'ins-tint-blue' : 'ins-tint-green'}">
            <div class="ins-card-head"><span>${wholeFile ? 'Whole-file transfer' : 'Incremental transfer'}</span><small>${escapeText(status)}</small></div>
            <div class="ins-details">${stats.map(({ label, value }) => `<div class="ins-detail"><i class="ins-detail-dot ins-dot-blue"></i><span>${label}</span><strong>${value}</strong></div>`).join('')}</div>
        </section>`;
}

function renderPage() {
    if (!pageEl) return;

    // Use the selected direction's own files and remember each selection.
    const receiving = currentView === 'received';
    const fileNames = fileNamesByRecency(receiving ? [...receiveRows, ...conflictRows] : syncRows);
    if (!fileNames.includes(selectedFiles[currentView])) selectedFiles[currentView] = fileNames[0] ?? '';
    const selected = selectedFiles[currentView];
    const fileOptions = fileNames.map((fileName) => `<option value="${escapeText(fileName)}"${fileName === selected ? ' selected' : ''}>${escapeText(fileName)}</option>`).join('');

    // Show actual receipt data when available and keep historical conflict checks readable.
    const sentRow = syncRows.findLast((row) => row.file === selected);
    const receivedRow = receiveRows.findLast((row) => row.file === selected);
    const selectedTime = receiving
        ? receivedRow?.time ?? conflictRows.findLast((row) => row.file === selected)?.time
        : sentRow?.time;
    const subtitle = selectedTime
        ? `${escapeText(selected)} · ${escapeText(formatTime(selectedTime))}`
        : receiving ? 'No incoming transfers logged yet' : 'No outgoing transfers logged yet';

    let cards: string;
    if (receiving) {
        const receipt = receivedRow ? transferStatsCard(receivedRow)
            : `<section class="ins-card ins-span-4 ins-tint-green"><div class="ins-card-head"><span>No verified receipt recorded</span></div><p class="ins-empty">Chunk and byte totals appear after an incoming file is verified and saved on this device.</p></section>`;
        cards = receipt + conflictCheckCard(selected) + conflictSummaryCard();
    } else if (sentRow) {
        cards = transferStatsCard(sentRow);
        if (sentRow.outcome === 'synced' && sentRow.mode === 'incremental') {
            cards += dataSavedCard(sentRow) + chunkTilesCard(sentRow) + shareCard(sentRow);
        }
        if (sentRow.outcome === 'synced') cards += timeCard(sentRow) + detailsCard(sentRow);
        if (chunkSyncs().length > 0) cards += historyCard() + chunkSizeCard();
    } else {
        cards = `<section class="ins-card ins-span-12 ins-tint-blue"><div class="ins-card-head"><span>Nothing sent yet</span></div><p class="ins-empty">Send a file from Sync Workspace to see its transfer here.</p></section>`;
    }

    pageEl.innerHTML = `
        <header class="ins-header">
            <div class="ins-title">
                <button id="insights-back" class="ins-icon-button" type="button" aria-label="Back to workspace"></button>
                <div><h1>Sync Insights</h1><p><i class="ins-live-dot"></i>${subtitle}</p></div>
            </div>
            <div class="ins-controls">
                <div class="ins-toggle" role="group" aria-label="Transfer direction">
                    <button type="button" data-view="sent" aria-pressed="${!receiving}" class="${!receiving ? 'ins-on' : ''}">Sent</button>
                    <button type="button" data-view="received" aria-pressed="${receiving}" class="${receiving ? 'ins-on' : ''}">Received</button>
                </div>
                <label class="ins-file-pick" for="insights-file">File
                    <select id="insights-file" ${fileNames.length ? '' : 'disabled'}>${fileOptions || '<option>No files yet</option>'}</select>
                </label>
                <button id="insights-refresh" class="ins-icon-button" type="button" aria-label="Reload the logs"></button>
                <button id="insights-replay" class="ins-replay" type="button">Replay</button>
            </div>
        </header>
        <div class="ins-grid">
            ${metricsErrors.length ? `<section class="ins-card ins-span-12 ins-tint-red" role="status">Could not load ${metricsErrors.join(', ')}.</section>` : ''}
            ${cards}
        </div>`;

    // Reconnect the controls after rendering the selected direction.
    pageEl.querySelector('#insights-back')?.appendChild(createLucideIcon(ArrowLeft, { size: 16 }));
    const refreshButton = pageEl.querySelector<HTMLButtonElement>('#insights-refresh');
    refreshButton?.appendChild(createLucideIcon(RefreshCw, { size: 15 }));
    pageEl.querySelector('#insights-back')?.addEventListener('click', closeInsights);
    pageEl.querySelector('#insights-replay')?.addEventListener('click', playAnimations);
    refreshButton?.addEventListener('click', async () => {
        refreshButton.disabled = true;
        await loadMetrics();
        renderPage();
    });
    pageEl.querySelector<HTMLSelectElement>('#insights-file')?.addEventListener('change', (changeEvent) => {
        selectedFiles[currentView] = (changeEvent.target as HTMLSelectElement).value;
        renderPage();
        pageEl?.querySelector<HTMLSelectElement>('#insights-file')?.focus();
    });
    pageEl.querySelectorAll<HTMLButtonElement>('.ins-toggle button').forEach((toggleButton) => {
        toggleButton.addEventListener('click', () => {
            currentView = toggleButton.dataset.view === 'received' ? 'received' : 'sent';
            renderPage();
            pageEl?.querySelector<HTMLButtonElement>('.ins-toggle .ins-on')?.focus();
        });
    });
    playAnimations();
}

// restart every transition and count-up on the page
function playAnimations() {
    if (!pageEl) return;
    pageEl.classList.remove('ins-play');
    // reading layout here makes the browser start the transitions again
    void pageEl.offsetWidth;
    requestAnimationFrame(() => pageEl?.classList.add('ins-play'));

    cancelAnimationFrame(countFrame);
    const counters = Array.from(pageEl.querySelectorAll<HTMLElement>('[data-count]'));
    const startTime = performance.now();
    const duration = 1600;
    const step = (now: number) => {
        const progress = Math.min((now - startTime) / duration, 1);
        const eased = 1 - Math.pow(1 - progress, 3);
        for (const counter of counters) {
            const target = Number(counter.dataset.count ?? 0);
            const decimals = Number(counter.dataset.decimals ?? 0);
            const shownValue = target * eased;
            counter.textContent = `${shownValue.toLocaleString(undefined, { minimumFractionDigits: decimals, maximumFractionDigits: decimals })}${counter.dataset.suffix ?? ''}`;
        }
        if (progress < 1) countFrame = requestAnimationFrame(step);
    };
    countFrame = requestAnimationFrame(step);
}