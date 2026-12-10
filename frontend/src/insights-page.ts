// Author: Santosh Tripathee

/*
 * Sync Insights dashboard controller for FileSync.
 * Reads recorded transfer and conflict CSV metrics from Go and renders
 * animated comparison cards for sent and received synchronization activity.
 */

import { GetConflictMetrics, GetSyncMetrics } from '../wailsjs/go/main/App';
import { Activity, ArrowLeft, createLucideIcon, RefreshCw } from './icons';

import './insights-page.css';

// Record structure emitted by Go for each logged outgoing sync attempt.
interface OutgoingSyncMetric {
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

// Record structure emitted by Go for each incoming conflict check.
interface IncomingCheckMetric {
    time: string;
    file: string;
    fileSizeBytes: number;
    decision: string;
    detectionMs: number;
}

type DirectionFilterMode = 'sent' | 'received';

// Baseline chunk sizes always displayed in the chunk-size comparison card.
const baselineChunkSizes = [1024, 4096, 16384, 65536, 262144];
const maxRenderedTiles = 512;

// Shared dashboard state preserved across direction switches and reloads.
let sidebarInsightsBtn: HTMLButtonElement | null = null;
let dashboardOverlayRoot: HTMLDivElement | null = null;
let cachedSyncMetrics: OutgoingSyncMetric[] = [];
let cachedCheckMetrics: IncomingCheckMetric[] = [];
let activeViewDirection: DirectionFilterMode = 'sent';
let activeTargetFile = '';
let counterFrameHandle = 0;

/**
 * Verify that Wails Go backend bindings are attached to the window object.
 */
const goApiMounted = () => Boolean((window as { go?: unknown }).go);

/**
 * Insert the Sync Insights sidebar button beneath Archive, construct the
 * full-screen overlay container, and wire Escape and navigation listeners.
 */
export function setupInsightsPage() {
    const archiveTriggerBtn = document.querySelector<HTMLButtonElement>('#archive-button');
    if (!archiveTriggerBtn || document.getElementById('insights-button')) return;

    // Build and insert the sidebar button immediately after Archive.
    sidebarInsightsBtn = document.createElement('button');
    sidebarInsightsBtn.id = 'insights-button';
    sidebarInsightsBtn.type = 'button';
    sidebarInsightsBtn.className = 'sidebar-action';
    const buttonIconSlot = document.createElement('span');
    buttonIconSlot.className = 'nav-icon-slot';
    buttonIconSlot.appendChild(createLucideIcon(Activity, { size: 16 }));
    const buttonTextSpan = document.createElement('span');
    buttonTextSpan.textContent = 'Sync Insights';
    sidebarInsightsBtn.append(buttonIconSlot, buttonTextSpan);
    archiveTriggerBtn.insertAdjacentElement('afterend', sidebarInsightsBtn);
    sidebarInsightsBtn.addEventListener('click', () => { void launchInsightsView(); });

    // Create the hidden Insights overlay container inside document.body.
    dashboardOverlayRoot = document.createElement('div');
    dashboardOverlayRoot.id = 'insights-page';
    dashboardOverlayRoot.className = 'insights-page';
    dashboardOverlayRoot.hidden = true;
    document.body.appendChild(dashboardOverlayRoot);

    // Dismiss Insights whenever another primary sidebar destination is chosen.
    for (const sidebarButtonId of [
        'sync-dashboard-tab',
        'connections-tab',
        'conflicts-button',
        'archive-button',
        'settings-button',
    ]) {
        document.getElementById(sidebarButtonId)?.addEventListener('click', dismissInsightsView);
    }

    // Dismiss Insights on Escape key press.
    document.addEventListener('keydown', (keyboardEvtObj) => {
        if (keyboardEvtObj.key === 'Escape' && dashboardOverlayRoot && !dashboardOverlayRoot.hidden) {
            dismissInsightsView();
        }
    });
}

/**
 * Open the Insights overlay, refresh backend metrics, and render the cards.
 */
async function launchInsightsView() {
    if (!dashboardOverlayRoot) return;

    // Reveal the page and highlight the active sidebar navigation entry.
    dashboardOverlayRoot.hidden = false;
    document.body.classList.add('insights-open');
    sidebarInsightsBtn?.classList.add('insights-nav-open');
    sidebarInsightsBtn?.setAttribute('aria-current', 'page');

    await fetchMetricLogs();
    rebuildDashboardMarkup();
}

/**
 * Hide the Insights overlay, clear active navigation styling, and cancel
 * any running counter animation frame.
 */
function dismissInsightsView() {
    if (!dashboardOverlayRoot || dashboardOverlayRoot.hidden) return;

    dashboardOverlayRoot.hidden = true;
    document.body.classList.remove('insights-open');
    cancelAnimationFrame(counterFrameHandle);
    sidebarInsightsBtn?.classList.remove('insights-nav-open');
    sidebarInsightsBtn?.removeAttribute('aria-current');
}

/**
 * Load sync and conflict CSV logs concurrently from the Go backend.
 */
async function fetchMetricLogs() {
    if (!goApiMounted()) {
        cachedSyncMetrics = [];
        cachedCheckMetrics = [];
        return;
    }

    try {
        const [loadedSyncList, loadedCheckList] = await Promise.all([
            GetSyncMetrics(),
            GetConflictMetrics(),
        ]);
        cachedSyncMetrics = (loadedSyncList ?? []) as OutgoingSyncMetric[];
        cachedCheckMetrics = (loadedCheckList ?? []) as IncomingCheckMetric[];
    } catch (metricFetchErr) {
        console.error('Could not read the performance logs:', metricFetchErr);
        cachedSyncMetrics = [];
        cachedCheckMetrics = [];
    }
}

/**
 * Escape HTML-sensitive characters before interpolating filenames into markup.
 */
function sanitizeHtmlText(rawTextInput: string): string {
    return rawTextInput.replace(
        /[&<>"']/g,
        (matchedCharToken) => ({
            '&': '&amp;',
            '<': '&lt;',
            '>': '&gt;',
            '"': '&quot;',
            "'": '&#39;',
        }[matchedCharToken] as string),
    );
}

/**
 * Format a byte count into B, KB, or MB strings for Insights cards.
 */
function formatMetricBytes(byteTotalValue: number): string {
    if (byteTotalValue < 1024) return `${Math.round(byteTotalValue)} B`;
    if (byteTotalValue < 1024 * 1024) return `${(byteTotalValue / 1024).toFixed(1)} KB`;
    return `${(byteTotalValue / (1024 * 1024)).toFixed(2)} MB`;
}

/**
 * Format a chunk size value in binary KiB or B units.
 */
function formatBlockUnit(chunkByteSize: number): string {
    return chunkByteSize >= 1024 ? `${chunkByteSize / 1024} KiB` : `${chunkByteSize} B`;
}

/**
 * Format a recorded timestamp string into local short date-time notation.
 */
function formatMetricDate(rawTimestampStr: string): string {
    const parsedDateVal = new Date(rawTimestampStr);
    if (Number.isNaN(parsedDateVal.getTime())) return rawTimestampStr;
    return parsedDateVal.toLocaleString(undefined, {
        month: 'short',
        day: 'numeric',
        hour: 'numeric',
        minute: '2-digit',
    });
}

/**
 * Truncate long filenames for compact axis ticks while preserving full tooltips.
 */
function trimAxisFilename(fullFilePath: string): string {
    const baseFileName = fullFilePath.split('/').pop() ?? fullFilePath;
    return baseFileName.length > 12 ? `${baseFileName.slice(0, 11)}…` : baseFileName;
}

/**
 * Compute the total bytes required for a whole-file send including metadata.
 */
function computeWholeBytes(metricRecordRow: OutgoingSyncMetric): number {
    return metricRecordRow.fileSizeBytes + metricRecordRow.metadataBytes;
}

/**
 * Compute the percentage of transfer bytes saved by incremental sync.
 */
function computeSavingsRatio(metricRecordRow: OutgoingSyncMetric): number {
    const wholeTransferBytes = computeWholeBytes(metricRecordRow);
    if (wholeTransferBytes <= 0) return 0;
    return Math.max(0, (1 - metricRecordRow.totalBytesSent / wholeTransferBytes) * 100);
}

/**
 * Filter outgoing metrics to successful incremental transfers only.
 */
function filterIncrementalRuns(): OutgoingSyncMetric[] {
    return cachedSyncMetrics.filter(
        (metricRecordRow) => metricRecordRow.mode === 'incremental' && metricRecordRow.outcome !== 'failed',
    );
}

/**
 * Return distinct filenames with successful incremental runs, newest first.
 */
function collectTrackedFiles(): string[] {
    const uniqueFileList: string[] = [];
    const incrementalRunList = filterIncrementalRuns();
    for (let entryIndex = incrementalRunList.length - 1; entryIndex >= 0; entryIndex--) {
        const candidateFileName = incrementalRunList[entryIndex].file;
        if (!uniqueFileList.includes(candidateFileName)) {
            uniqueFileList.push(candidateFileName);
        }
    }
    return uniqueFileList;
}

/**
 * Return the latest successful incremental transfer record for a filename.
 */
function findLatestIncremental(targetFileName: string): OutgoingSyncMetric | undefined {
    const matchingRunList = filterIncrementalRuns().filter(
        (metricRecordRow) => metricRecordRow.file === targetFileName,
    );
    return matchingRunList[matchingRunList.length - 1];
}

/**
 * Return the latest successful whole-file benchmark record for a filename.
 */
function findLatestWhole(targetFileName: string): OutgoingSyncMetric | undefined {
    const matchingRunList = cachedSyncMetrics.filter(
        (metricRecordRow) =>
            metricRecordRow.mode === 'whole-file' &&
            metricRecordRow.outcome !== 'failed' &&
            metricRecordRow.file === targetFileName,
    );
    return matchingRunList[matchingRunList.length - 1];
}

/**
 * Generate an SVG linearGradient definition for metric rings and charts.
 */
function createSvgGradient(gradientElementId: string, startHexColor: string, endHexColor: string): string {
    return `<defs><linearGradient id="${gradientElementId}" x1="0" y1="0" x2="1" y2="1"><stop offset="0%" stop-color="${startHexColor}"></stop><stop offset="100%" stop-color="${endHexColor}"></stop></linearGradient></defs>`;
}

/**
 * Generate SVG track and arc circles for an animated donut progress ring.
 */
function createRingCircles(
    circleRadiusPx: number,
    strokeWidthPx: number,
    fillFractionNum: number,
    gradientElementId: string,
    svgViewSize: number,
): string {
    const ringPerimeter = 2 * Math.PI * circleRadiusPx;
    const clampedArcLen = ringPerimeter * Math.min(Math.max(fillFractionNum, 0), 1);
    const centerCoordPx = svgViewSize / 2;
    return `
        <circle cx="${centerCoordPx}" cy="${centerCoordPx}" r="${circleRadiusPx}" fill="none" class="ins-ring-track" stroke-width="${strokeWidthPx}"></circle>
        <circle cx="${centerCoordPx}" cy="${centerCoordPx}" r="${circleRadiusPx}" fill="none" stroke="url(#${gradientElementId})" stroke-width="${strokeWidthPx}" stroke-linecap="round"
            class="ins-ring-arc" style="--dash: ${clampedArcLen.toFixed(1)} ${ringPerimeter.toFixed(1)}; --empty: 0 ${ringPerimeter.toFixed(1)}" transform="rotate(-90 ${centerCoordPx} ${centerCoordPx})"></circle>`;
}

/**
 * Render an animated numeric span starting at zero for counter replay.
 */
function createAnimatedSpan(targetNumericVal: number, decimalPlacesNum: number, unitSuffixStr = ''): string {
    const escapedSuffix = sanitizeHtmlText(unitSuffixStr);
    return `<span data-count="${targetNumericVal}" data-decimals="${decimalPlacesNum}" data-suffix="${escapedSuffix}">0${escapedSuffix}</span>`;
}

/**
 * Build the Data Saved card comparing chunked sync against whole-file cost.
 */
function renderSavingsCard(metricRecordRow: OutgoingSyncMetric): string {
    const savedPercentVal = computeSavingsRatio(metricRecordRow);
    const wholeTransferBytes = computeWholeBytes(metricRecordRow);
    const sentWidthShare = wholeTransferBytes > 0
        ? Math.max((metricRecordRow.totalBytesSent / wholeTransferBytes) * 100, 1.5)
        : 0;

    return `
        <section class="ins-card ins-span-3 ins-tint-blue" style="--i: 0">
            <div class="ins-card-head"><span>Data saved</span><span class="ins-pill ins-pill-blue">vs whole file</span></div>
            <div class="ins-ring-box">
                <svg width="112" height="112" viewBox="0 0 128 128" role="img" aria-label="Data saved">${createSvgGradient('insRingSaved', '#2563eb', '#e11d48')}${createRingCircles(54, 13, savedPercentVal / 100, 'insRingSaved', 128)}</svg>
                <div class="ins-ring-label"><strong>${createAnimatedSpan(savedPercentVal, 1, '%')}</strong><small>less data</small></div>
            </div>
            <div class="ins-bars">
                <div class="ins-bar-row"><span>Chunk sync</span><b class="ins-blue">${formatMetricBytes(metricRecordRow.totalBytesSent)}</b></div>
                <div class="ins-bar-track"><div class="ins-bar-fill ins-fill-blue" style="--w: ${sentWidthShare.toFixed(1)}%"></div></div>
                <div class="ins-bar-row"><span>Whole file</span><b class="ins-red">${formatMetricBytes(wholeTransferBytes)}</b></div>
                <div class="ins-bar-track"><div class="ins-bar-fill ins-fill-red" style="--w: 100%"></div></div>
            </div>
        </section>`;
}

/**
 * Build the chunk tile visualization card capped at maxRenderedTiles cells.
 */
function renderTileGridCard(metricRecordRow: OutgoingSyncMetric): string {
    const chunksPerTileNum = Math.max(1, Math.ceil(metricRecordRow.totalChunks / maxRenderedTiles));
    const renderedTileTotal = Math.ceil(metricRecordRow.totalChunks / chunksPerTileNum);
    const highlightedTileTotal = metricRecordRow.chunksSent > 0
        ? Math.max(1, Math.round(metricRecordRow.chunksSent / chunksPerTileNum))
        : 0;

    // Assign staggered delays so scanned tiles appear before transmitted tiles.
    const tileMarkupParts: string[] = [];
    for (let tileIdx = 0; tileIdx < renderedTileTotal; tileIdx++) {
        const tileWasSent = tileIdx < highlightedTileTotal;
        const animDelayMs = tileWasSent
            ? 900 + tileIdx * Math.min(12, 700 / Math.max(highlightedTileTotal, 1))
            : tileIdx * (800 / renderedTileTotal);
        tileMarkupParts.push(`<i class="ins-tile${tileWasSent ? ' ins-tile-sent' : ''}" style="--d: ${Math.round(animDelayMs)}ms"></i>`);
    }

    const scaleNoteText = chunksPerTileNum > 1 ? `1 tile = ${chunksPerTileNum} chunks` : '1 tile = 1 chunk';
    const skippedChunkCount = Math.max(metricRecordRow.totalChunks - metricRecordRow.chunksSent, 0);

    return `
        <section class="ins-card ins-span-5 ins-tint-indigo" style="--i: 1">
            <div class="ins-card-head"><span>Chunks sent <small>· ${scaleNoteText} of ${formatBlockUnit(metricRecordRow.chunkSizeBytes)}</small></span>
                <span class="ins-legend"><i class="ins-key"></i>Skipped<i class="ins-key ins-key-sent"></i>Sent</span></div>
            <div class="ins-tiles-box"><div class="ins-tiles">${tileMarkupParts.join('')}</div></div>
            <div class="ins-stat-row">
                <div class="ins-stat ins-stat-blue"><strong>${createAnimatedSpan(metricRecordRow.chunksSent, 0)}</strong><span>sent</span></div>
                <div class="ins-stat ins-stat-indigo"><strong>${createAnimatedSpan(skippedChunkCount, 0)}</strong><span>skipped</span></div>
                <div class="ins-stat ins-stat-red"><strong>${createAnimatedSpan(metricRecordRow.totalChunks, 0)}</strong><span>total</span></div>
            </div>
        </section>`;
}

/**
 * Build the Share of the File card with three animated donut ratios.
 */
function renderShareRingsCard(metricRecordRow: OutgoingSyncMetric): string {
    const wholeTransferBytes = computeWholeBytes(metricRecordRow);
    const donutSpecList = [
        {
            label: 'Chunks sent',
            share: metricRecordRow.totalChunks > 0 ? metricRecordRow.chunksSent / metricRecordRow.totalChunks : 0,
            id: 'insDonutA',
            from: '#2563eb',
            to: '#1d4ed8',
        },
        {
            label: 'Data sent',
            share: wholeTransferBytes > 0 ? metricRecordRow.totalBytesSent / wholeTransferBytes : 0,
            id: 'insDonutB',
            from: '#e11d48',
            to: '#be123c',
        },
        {
            label: 'Metadata',
            share: metricRecordRow.fileSizeBytes > 0 ? metricRecordRow.metadataBytes / metricRecordRow.fileSizeBytes : 0,
            id: 'insDonutC',
            from: '#9333ea',
            to: '#4f46e5',
        },
    ];

    const donutCardsHtml = donutSpecList.map((donutEntryItem) => `
        <div class="ins-donut">
            <div class="ins-donut-ring">
                <svg width="92" height="92" viewBox="0 0 92 92" role="img" aria-label="${donutEntryItem.label}">${createSvgGradient(donutEntryItem.id, donutEntryItem.from, donutEntryItem.to)}${createRingCircles(36, 9, Math.max(donutEntryItem.share, 0.012), donutEntryItem.id, 92)}</svg>
                <strong>${createAnimatedSpan(donutEntryItem.share * 100, donutEntryItem.share < 0.1 ? 1 : 0, '%')}</strong>
            </div>
            <span>${donutEntryItem.label}</span>
        </div>`).join('');

    return `
        <section class="ins-card ins-span-4 ins-tint-red" style="--i: 2">
            <div class="ins-card-head"><span>Share of the file</span></div>
            <div class="ins-donuts">${donutCardsHtml}</div>
        </section>`;
}

/**
 * Build the trend line chart across the last eight incremental transfers.
 */
function renderTrendChartCard(): string {
    const recentSyncSlice = filterIncrementalRuns().slice(-8);
    if (recentSyncSlice.length < 2) {
        return `<section class="ins-card ins-span-5 ins-tint-purple" style="--i: 3"><div class="ins-card-head"><span>Data saved · recent syncs</span></div><p class="ins-empty">Sync a few more files to see the trend here.</p></section>`;
    }

    // Map each recent run into 400x100 SVG coordinates.
    const lastSliceIndex = recentSyncSlice.length - 1;
    const plottedPointList = recentSyncSlice.map((metricRecordRow, pointIdx) => ({
        x: (pointIdx / lastSliceIndex) * 400,
        y: 100 - computeSavingsRatio(metricRecordRow),
        row: metricRecordRow,
    }));
    const polylinePathD = plottedPointList
        .map((pointItem, pointIdx) => `${pointIdx === 0 ? 'M' : 'L'} ${pointItem.x.toFixed(1)} ${pointItem.y.toFixed(1)}`)
        .join(' ');
    const areaFillPathD = `${polylinePathD} L 400 100 L 0 100 Z`;

    // Highlight the newest plotted point matching the selected file.
    const activePointIndex = recentSyncSlice.map((rowItem) => rowItem.file).lastIndexOf(activeTargetFile);
    const pointDotMarkup = plottedPointList.map((pointItem, pointIdx) => {
        const dotSelected = pointIdx === activePointIndex;
        return `<i class="ins-dot${dotSelected ? ' ins-dot-on' : ''}" style="left: ${(pointItem.x / 4).toFixed(2)}%; top: ${pointItem.y.toFixed(1)}%; --d: ${Math.round(300 + pointIdx * 150)}ms" title="${sanitizeHtmlText(pointItem.row.file)}: ${computeSavingsRatio(pointItem.row).toFixed(1)}%"></i>`;
    }).join('');
    const axisTickMarkup = recentSyncSlice
        .map((rowItem) => `<span title="${sanitizeHtmlText(rowItem.file)}">${sanitizeHtmlText(trimAxisFilename(rowItem.file))}</span>`)
        .join('');

    return `
        <section class="ins-card ins-span-5 ins-tint-purple" style="--i: 3">
            <div class="ins-card-head"><span>Data saved · last ${recentSyncSlice.length} syncs</span><small>${formatMetricDate(recentSyncSlice[lastSliceIndex].time)}</small></div>
            <div class="ins-chart">
                <div class="ins-axis"><span>100%</span><span>50%</span><span>0%</span></div>
                <div class="ins-plot-col">
                    <div class="ins-plot">
                        <svg viewBox="0 0 400 100" preserveAspectRatio="none" role="img" aria-label="Data saved in recent syncs">
                            <defs>
                                <linearGradient id="insLine" x1="0" y1="0" x2="1" y2="0"><stop offset="0%" stop-color="#2563eb"></stop><stop offset="55%" stop-color="#9333ea"></stop><stop offset="100%" stop-color="#e11d48"></stop></linearGradient>
                                <linearGradient id="insArea" x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stop-color="#e11d48" stop-opacity="0.45"></stop><stop offset="100%" stop-color="#4f46e5" stop-opacity="0"></stop></linearGradient>
                            </defs>
                            <path class="ins-area" d="${areaFillPathD}" fill="url(#insArea)"></path>
                            <path class="ins-line" d="${polylinePathD}" fill="none" stroke="url(#insLine)" stroke-width="3" vector-effect="non-scaling-stroke" stroke-linecap="round" stroke-linejoin="round"></path>
                        </svg>
                        ${pointDotMarkup}
                    </div>
                    <div class="ins-ticks">${axisTickMarkup}</div>
                </div>
            </div>
        </section>`;
}

/**
 * Build the Sync Time capsule bar card comparing prepare, transfer, total,
 * and optional whole-file baseline durations.
 */
function renderTimingCard(metricRecordRow: OutgoingSyncMetric): string {
    const wholeBaselineRow = findLatestWhole(metricRecordRow.file);
    const capsuleMetricList = [
        { label: 'Prepare', ms: metricRecordRow.prepareMs, kind: 'blue' },
        { label: 'Transfer', ms: metricRecordRow.transferMs, kind: 'blue' },
        { label: 'Total', ms: metricRecordRow.totalMs, kind: 'indigo' },
    ];
    if (wholeBaselineRow) {
        capsuleMetricList.push({ label: 'Whole file', ms: wholeBaselineRow.totalMs, kind: 'red' });
    }

    // Normalize capsule heights against the longest measured duration.
    const maxDurationMs = Math.max(...capsuleMetricList.map((capsuleItem) => capsuleItem.ms), 1);
    const capsuleMarkupHtml = capsuleMetricList.map((capsuleItem, capsuleIdx) => `
        <div class="ins-capsule">
            <span class="ins-capsule-value">${createAnimatedSpan(capsuleItem.ms, 0, ' ms')}</span>
            <div class="ins-capsule-bar ins-cap-${capsuleItem.kind}" style="--h: ${Math.max((capsuleItem.ms / maxDurationMs) * 100, 4).toFixed(1)}%; --d: ${capsuleIdx * 120}ms"></div>
            <span class="ins-capsule-label">${capsuleItem.label}</span>
        </div>`).join('');

    return `
        <section class="ins-card ins-span-4 ins-tint-blue" style="--i: 4">
            <div class="ins-card-head"><span>Sync time</span><small>${wholeBaselineRow ? 'chunk sync vs whole file' : 'no whole-file send of this file yet'}</small></div>
            <div class="ins-capsules">${capsuleMarkupHtml}</div>
        </section>`;
}

/**
 * Build the Sync Details card listing metadata, chunk size, CPU time, and storage.
 */
function renderDetailsCard(metricRecordRow: OutgoingSyncMetric): string {
    const detailEntryList = [
        { label: 'Metadata', value: createAnimatedSpan(metricRecordRow.metadataBytes, 0, ' B'), kind: 'purple' },
        { label: 'Chunk size', value: sanitizeHtmlText(formatBlockUnit(metricRecordRow.chunkSizeBytes)), kind: 'blue' },
        {
            label: 'CPU time',
            value: createAnimatedSpan(metricRecordRow.cpuMs, metricRecordRow.cpuMs < 100 ? 1 : 0, ' ms'),
            kind: 'red',
        },
        {
            label: 'Disk used by chunks',
            value: createAnimatedSpan(metricRecordRow.chunkStorageBytes / (1024 * 1024), 1, ' MB'),
            kind: 'green',
        },
    ];
    const detailRowsHtml = detailEntryList
        .map((detailEntryItem) => `<div class="ins-detail"><i class="ins-detail-dot ins-dot-${detailEntryItem.kind}"></i><span>${detailEntryItem.label}</span><strong>${detailEntryItem.value}</strong></div>`)
        .join('');

    return `
        <section class="ins-card ins-span-3 ins-tint-teal" style="--i: 5">
            <div class="ins-card-head"><span>Sync details</span></div>
            <div class="ins-details">${detailRowsHtml}</div>
        </section>`;
}

/**
 * Generate a deterministic 32-bar visual fingerprint from a numeric seed.
 */
function createBarFingerprint(seedInputNum: number, barClassToken: string, rowOrderIdx: number): string {
    let prngStateVal = seedInputNum * 9301 + 49297;
    const barMarkupParts: string[] = [];
    for (let barStepIdx = 0; barStepIdx < 32; barStepIdx++) {
        prngStateVal = (prngStateVal * 9301 + 49297) % 233280;
        const barHeightPct = 30 + Math.round((prngStateVal / 233280) * 70);
        barMarkupParts.push(`<i class="${barClassToken}" style="height: ${barHeightPct}%; --d: ${rowOrderIdx * 220 + barStepIdx * 18}ms"></i>`);
    }
    return barMarkupParts.join('');
}

/**
 * Build the Conflict Check card visualizing the latest incoming file verdict.
 */
function renderConflictCheckCard(): string {
    const newestCheckRow = cachedCheckMetrics[cachedCheckMetrics.length - 1];
    if (!newestCheckRow) {
        return `<section class="ins-card ins-span-5 ins-tint-green ins-receiver" style="--i: 6"><div class="ins-card-head"><span>Conflict check on this device</span></div><p class="ins-empty">No files received yet. When another device sends a file here, its conflict check shows up.</p></section>`;
    }

    const decisionToken = newestCheckRow.decision;
    const conflictOccurred = decisionToken === 'conflict';

    // Select visual fingerprint seeds and labels matching the recorded decision.
    const localCopySeed = decisionToken === 'accept-remote' ? 1 : decisionToken === 'in-sync' ? 2 : 3;
    const remoteCopySeed = decisionToken === 'keep-local' ? 1 : 2;
    const localBadgePair = decisionToken === 'accept-remote'
        ? ['Same as base', 'ins-tag-green']
        : decisionToken === 'in-sync'
            ? ['Same as incoming', 'ins-tag-green']
            : ['Changed here', 'ins-tag-red'];
    const remoteBadgePair = decisionToken === 'keep-local'
        ? ['Same as base', 'ins-tag-green']
        : ['Changed on sender', 'ins-tag-blue'];

    const decisionCopyMap: Record<string, [string, string]> = {
        'conflict': ['CONFLICT FOUND', 'Both copies changed. Nothing was overwritten.'],
        'accept-remote': ['NO CONFLICT', 'Only the sender changed it. Your copy was updated.'],
        'in-sync': ['ALREADY IN SYNC', 'Both copies were already the same.'],
        'keep-local': ['KEPT YOURS', 'Only your copy changed, so it was kept.'],
    };
    const [verdictHeadingStr, verdictSummaryStr] = decisionCopyMap[decisionToken] ?? ['CHECKED', decisionToken];

    return `
        <section class="ins-card ins-span-5 ${conflictOccurred ? 'ins-tint-red' : 'ins-tint-green'} ins-receiver" style="--i: 6">
            <div class="ins-card-head"><span>Conflict check on this device</span><small title="${sanitizeHtmlText(newestCheckRow.file)}">${sanitizeHtmlText(trimAxisFilename(newestCheckRow.file))} · ${formatMetricBytes(newestCheckRow.fileSizeBytes)}</small></div>
            <div class="ins-check">
                <div class="ins-fingerprints">
                    <div class="ins-fp"><div class="ins-fp-head"><span>Base (last synced)</span><b class="ins-tag">Reference</b></div><div class="ins-fp-bars">${createBarFingerprint(1, 'ins-fp-gray', 0)}</div></div>
                    <div class="ins-fp"><div class="ins-fp-head"><span>Your copy</span><b class="ins-tag ${localBadgePair[1]}">${localBadgePair[0]}</b></div><div class="ins-fp-bars">${createBarFingerprint(localCopySeed, localCopySeed === 1 ? 'ins-fp-gray' : localCopySeed === 2 ? 'ins-fp-blue' : 'ins-fp-red', 1)}</div></div>
                    <div class="ins-fp"><div class="ins-fp-head"><span>Incoming file</span><b class="ins-tag ${remoteBadgePair[1]}">${remoteBadgePair[0]}</b></div><div class="ins-fp-bars">${createBarFingerprint(remoteCopySeed, remoteCopySeed === 1 ? 'ins-fp-gray' : 'ins-fp-blue', 2)}</div></div>
                </div>
                <div class="ins-check-side">
                    <div class="ins-stopwatch"><span>Check time</span><strong>${createAnimatedSpan(newestCheckRow.detectionMs, 3)}<small> ms</small></strong></div>
                    <div class="ins-verdict ${conflictOccurred ? 'ins-verdict-red' : 'ins-verdict-green'}"><b>${verdictHeadingStr}</b><span>${verdictSummaryStr}</span></div>
                </div>
            </div>
        </section>`;
}

/**
 * Build the Chunk Size Comparison card aggregating savings and metadata overhead.
 */
function renderChunkSizeCard(): string {
    const groupedByChunkSize = new Map<number, OutgoingSyncMetric[]>();
    for (const metricRecordRow of filterIncrementalRuns()) {
        if (metricRecordRow.chunkSizeBytes <= 0) continue;
        groupedByChunkSize.set(
            metricRecordRow.chunkSizeBytes,
            [...(groupedByChunkSize.get(metricRecordRow.chunkSizeBytes) ?? []), metricRecordRow],
        );
    }

    const sortedChunkSizes = [...new Set([...baselineChunkSizes, ...groupedByChunkSize.keys()])]
        .sort((leftSizeVal, rightSizeVal) => leftSizeVal - rightSizeVal);

    // Aggregate bytes across all runs per chunk size before computing ratios.
    const sizeRowsMarkup = sortedChunkSizes.map((chunkSizeVal, sizeIdxNum) => {
        const sizeGroupRows = groupedByChunkSize.get(chunkSizeVal);
        if (!sizeGroupRows) {
            return `<div class="ins-size-row"><span>${formatBlockUnit(chunkSizeVal)}</span><div class="ins-size-track ins-size-pending"></div><b class="ins-muted">not run</b></div>`;
        }

        const summedSentBytes = sizeGroupRows.reduce((accSumVal, rowItem) => accSumVal + rowItem.totalBytesSent, 0);
        const summedWholeBytes = sizeGroupRows.reduce((accSumVal, rowItem) => accSumVal + computeWholeBytes(rowItem), 0);
        const summedFileBytes = sizeGroupRows.reduce((accSumVal, rowItem) => accSumVal + rowItem.fileSizeBytes, 0);
        const summedMetaBytes = sizeGroupRows.reduce((accSumVal, rowItem) => accSumVal + rowItem.metadataBytes, 0);

        const avgSavedPct = summedWholeBytes > 0 ? Math.max(0, (1 - summedSentBytes / summedWholeBytes) * 100) : 0;
        const avgMetaPct = summedFileBytes > 0 ? (summedMetaBytes / summedFileBytes) * 100 : 0;

        return `<div class="ins-size-row" title="${sizeGroupRows.length} syncs · metadata ${avgMetaPct.toFixed(1)}% of the file"><span>${formatBlockUnit(chunkSizeVal)}</span>
            <div class="ins-size-track"><div class="ins-size-fill ${sizeIdxNum % 2 ? 'ins-fill-red' : 'ins-fill-blue'}" style="--w: ${Math.max(avgSavedPct, 2).toFixed(1)}%; --d: ${sizeIdxNum * 120}ms"></div></div>
            <b>${avgSavedPct.toFixed(0)}% · ${avgMetaPct.toFixed(1)}%</b></div>`;
    }).join('');

    return `
        <section class="ins-card ins-span-4 ins-tint-purple" style="--i: 7">
            <div class="ins-card-head"><span>Chunk size comparison</span><small>avg saved · metadata</small></div>
            <div class="ins-sizes">${sizeRowsMarkup}</div>
        </section>`;
}

/**
 * Build the Received Files summary card showing conflict rate and check timings.
 */
function renderReceivedSummaryCard(): string {
    const totalCheckCount = cachedCheckMetrics.length;
    const detectedConflictTotal = cachedCheckMetrics.filter((rowItem) => rowItem.decision === 'conflict').length;
    const meanCheckMs = totalCheckCount
        ? cachedCheckMetrics.reduce((accSumVal, rowItem) => accSumVal + rowItem.detectionMs, 0) / totalCheckCount
        : 0;
    const peakCheckMs = totalCheckCount
        ? Math.max(...cachedCheckMetrics.map((rowItem) => rowItem.detectionMs))
        : 0;

    return `
        <section class="ins-card ins-span-3 ins-tint-green ins-receiver" style="--i: 8">
            <div class="ins-card-head"><span>Received files</span><small>conflict_metrics.csv</small></div>
            <div class="ins-summary">
                <div class="ins-ring-box ins-ring-small">
                    <svg width="100" height="100" viewBox="0 0 104 104" role="img" aria-label="Conflicts among received files">${createSvgGradient('insRingConflict', '#e11d48', '#9333ea')}${createRingCircles(42, 11, totalCheckCount ? detectedConflictTotal / totalCheckCount : 0, 'insRingConflict', 104)}</svg>
                    <div class="ins-ring-label"><strong>${createAnimatedSpan(detectedConflictTotal, 0)}</strong><small>of ${totalCheckCount}</small></div>
                </div>
                <div class="ins-summary-text">
                    <span>conflicts</span>
                    <div><small>Average check</small><b>${createAnimatedSpan(meanCheckMs, 3, ' ms')}</b></div>
                    <div><small>Slowest check</small><b>${createAnimatedSpan(peakCheckMs, 3, ' ms')}</b></div>
                </div>
            </div>
        </section>`;
}

/**
 * Reset CSS transitions and animate all numeric [data-count] elements from 0.
 */
function replayDashboardAnimations() {
    if (!dashboardOverlayRoot) return;

    // Force a reflow between removing and re-adding ins-play to restart CSS animations.
    dashboardOverlayRoot.classList.remove('ins-play');
    void dashboardOverlayRoot.offsetWidth;
    requestAnimationFrame(() => dashboardOverlayRoot?.classList.add('ins-play'));

    // Cancel any active animation frame and gather all numeric counter targets.
    cancelAnimationFrame(counterFrameHandle);
    const counterSpanNodes = Array.from(dashboardOverlayRoot.querySelectorAll<HTMLElement>('[data-count]'));
    const animationOriginMs = performance.now();
    const animationSpanMs = 1600;

    const advanceCounterFrame = (frameTimestampMs: number) => {
        const normalizedProgress = Math.min((frameTimestampMs - animationOriginMs) / animationSpanMs, 1);
        const easedProgressVal = 1 - Math.pow(1 - normalizedProgress, 3);

        for (const counterSpanEl of counterSpanNodes) {
            const targetNumericVal = Number(counterSpanEl.dataset.count ?? 0);
            const decimalPrecision = Number(counterSpanEl.dataset.decimals ?? 0);
            const currentInterpolatedVal = targetNumericVal * easedProgressVal;
            counterSpanEl.textContent = `${currentInterpolatedVal.toLocaleString(undefined, {
                minimumFractionDigits: decimalPrecision,
                maximumFractionDigits: decimalPrecision,
            })}${counterSpanEl.dataset.suffix ?? ''}`;
        }

        if (normalizedProgress < 1) {
            counterFrameHandle = requestAnimationFrame(advanceCounterFrame);
        }
    };

    counterFrameHandle = requestAnimationFrame(advanceCounterFrame);
}

/**
 * Render the complete Sync Insights header, grid cards, toast, and listeners.
 */
function rebuildDashboardMarkup() {
    if (!dashboardOverlayRoot) return;

    const trackedFileList = collectTrackedFiles();
    if (!trackedFileList.includes(activeTargetFile)) {
        activeTargetFile = trackedFileList[0] ?? '';
    }
    const selectedSyncRow = activeTargetFile ? findLatestIncremental(activeTargetFile) : undefined;

    const selectOptionsMarkup = trackedFileList
        .map((fileEntryName) => `<option value="${sanitizeHtmlText(fileEntryName)}"${fileEntryName === activeTargetFile ? ' selected' : ''}>${sanitizeHtmlText(fileEntryName)}</option>`)
        .join('');

    const headerSubtitleText = activeViewDirection === 'received'
        ? `Files received on this device · ${cachedCheckMetrics.length} checks logged`
        : selectedSyncRow
            ? `${sanitizeHtmlText(selectedSyncRow.file)} · ${formatMetricDate(selectedSyncRow.time)}`
            : 'No chunk syncs logged yet';

    const senderCardsMarkup = selectedSyncRow
        ? renderSavingsCard(selectedSyncRow)
            + renderTileGridCard(selectedSyncRow)
            + renderShareRingsCard(selectedSyncRow)
            + renderTrendChartCard()
            + renderTimingCard(selectedSyncRow)
            + renderDetailsCard(selectedSyncRow)
        : `<section class="ins-card ins-span-12 ins-tint-blue" style="--i: 0"><div class="ins-card-head"><span>Nothing sent yet</span></div><p class="ins-empty">Select a file in Sync Workspace and press Sync Now. Every send is logged and shows up here.</p></section>`;

    // Explain fixed-size chunk boundary shifting when every chunk was transmitted.
    const allChunksShifted = activeViewDirection === 'sent' && Boolean(
        selectedSyncRow && selectedSyncRow.totalChunks > 1 && selectedSyncRow.chunksSent >= selectedSyncRow.totalChunks,
    );

    dashboardOverlayRoot.innerHTML = `
        <header class="ins-header">
            <div class="ins-title">
                <button id="insights-back" class="ins-icon-button" type="button" aria-label="Back to workspace"></button>
                <div><h1>Sync Insights</h1><p><i class="ins-live-dot"></i>${headerSubtitleText}</p></div>
            </div>
            <div class="ins-controls">
                <div class="ins-toggle" role="group" aria-label="Which log to show">
                    <button type="button" data-view="sent" class="${activeViewDirection === 'sent' ? 'ins-on' : ''}">Sent</button>
                    <button type="button" data-view="received" class="${activeViewDirection === 'received' ? 'ins-on' : ''}">Received</button>
                </div>
                <label class="ins-file-pick" for="insights-file">File
                    <select id="insights-file" ${trackedFileList.length ? '' : 'disabled'}>${selectOptionsMarkup || '<option>No files yet</option>'}</select>
                </label>
                <button id="insights-refresh" class="ins-icon-button" type="button" aria-label="Reload the logs"></button>
                <button id="insights-replay" class="ins-replay" type="button">Replay</button>
            </div>
        </header>
        <div class="ins-grid${activeViewDirection === 'received' ? ' ins-view-received' : ''}">
            ${senderCardsMarkup}
            ${renderConflictCheckCard()}
            ${renderChunkSizeCard()}
            ${renderReceivedSummaryCard()}
        </div>
        <div class="ins-toast${allChunksShifted ? ' ins-toast-show' : ''}" role="status">
            <button id="insights-toast-close" class="ins-toast-close" type="button" aria-label="Close message">×</button>
            <b>Still a work in progress</b>
            <span>Every chunk of this file changed, which happens when data is added at the start. Fixed-size chunks all shift, so nothing is saved yet. Content-defined chunking (FastCDC) is our planned fix.</span>
        </div>`;

    // Attach icons and event handlers to newly generated header and toast controls.
    dashboardOverlayRoot.querySelector('#insights-back')?.appendChild(createLucideIcon(ArrowLeft, { size: 16 }));
    dashboardOverlayRoot.querySelector('#insights-refresh')?.appendChild(createLucideIcon(RefreshCw, { size: 15 }));
    dashboardOverlayRoot.querySelector('#insights-back')?.addEventListener('click', dismissInsightsView);
    dashboardOverlayRoot.querySelector('#insights-replay')?.addEventListener('click', replayDashboardAnimations);
    dashboardOverlayRoot.querySelector('#insights-toast-close')?.addEventListener('click', () => {
        dashboardOverlayRoot?.querySelector('.ins-toast')?.classList.remove('ins-toast-show');
    });

    dashboardOverlayRoot.querySelector('#insights-refresh')?.addEventListener('click', async () => {
        await fetchMetricLogs();
        rebuildDashboardMarkup();
    });
    dashboardOverlayRoot.querySelector<HTMLSelectElement>('#insights-file')?.addEventListener('change', (selectEvtObj) => {
        activeTargetFile = (selectEvtObj.target as HTMLSelectElement).value;
        rebuildDashboardMarkup();
    });
    dashboardOverlayRoot.querySelectorAll<HTMLButtonElement>('.ins-toggle button').forEach((toggleBtnEl) => {
        toggleBtnEl.addEventListener('click', () => {
            activeViewDirection = toggleBtnEl.dataset.view === 'received' ? 'received' : 'sent';
            rebuildDashboardMarkup();
        });
    });

    replayDashboardAnimations();
}
