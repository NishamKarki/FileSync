/*
 * This Sync Insights page was written by Santosh Tripathee.
 *
 * It visualizes synchronization data FileSync already records in
 * sync_metrics.csv and conflict_metrics.csv. The page reads those logs through
 * GetSyncMetrics and GetConflictMetrics from insights.go and does not create
 * artificial performance values on the frontend.
 */

import { GetConflictMetrics, GetSyncMetrics } from '../wailsjs/go/main/App';
import { Activity, ArrowLeft, RefreshCw, createLucideIcon } from './icons';

import './insights-page.css';


/*
 * Represents one sync_metrics.csv record returned by insights.go for a file
 * that this device attempted to send.
 */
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


/*
 * Represents one conflict_metrics.csv record created when this device checks
 * an incoming file for synchronization conflicts.
 */
interface ConflictRow {
    time: string;
    file: string;
    fileSizeBytes: number;
    decision: string;
    detectionMs: number;
}


/* Insights can focus on metrics for files sent or received by this device. */
type InsightsView = 'sent' | 'received';


/*
 * Chunk sizes shown in the comparison card even when a particular size has
 * not been tested yet.
 */
const standardChunkSizes = [1024, 4096, 16384, 65536, 262144];


/*
 * Limit the chunk visualization to 512 tiles. Larger files combine multiple
 * real chunks into one displayed tile so the card remains readable.
 */
const maxTiles = 512;


/* Page state shared between rendering and user interactions. */
let navButton: HTMLButtonElement | null = null;
let pageEl: HTMLDivElement | null = null;
let syncRows: SyncRow[] = [];
let conflictRows: ConflictRow[] = [];
let currentView: InsightsView = 'sent';
let selectedFile = '';
let countFrame = 0;


/*
 * Check whether Wails has mounted the generated Go bindings before attempting
 * to read backend performance logs.
 */
const bindingsAvailable = () => Boolean((window as { go?: unknown }).go);


/*
 * Create the Sync Insights sidebar button and page container.
 * This is called from setupArchivePanel so main-window.ts does not need
 * another initialization path.
 */
export function setupInsightsPage() {

    // Place Sync Insights immediately underneath Archive in the sidebar.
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

    navButton.addEventListener('click', () => {
        void openInsights();
    });


    // Insights is rendered as its own page layered over the normal workspace.
    pageEl = document.createElement('div');
    pageEl.id = 'insights-page';
    pageEl.className = 'insights-page';
    pageEl.hidden = true;
    document.body.appendChild(pageEl);


    // Selecting another main sidebar destination closes Insights.
    for (const otherID of [
        'sync-dashboard-tab',
        'connections-tab',
        'conflicts-button',
        'archive-button',
        'settings-button',
    ]) {
        document.getElementById(otherID)?.addEventListener('click', closeInsights);
    }


    // Escape returns to the normal workspace, matching the Settings page behavior.
    document.addEventListener('keydown', (keyEvent) => {
        if (keyEvent.key === 'Escape' && pageEl && !pageEl.hidden) {
            closeInsights();
        }
    });
}


/*
 * Open the Insights page, load the latest backend metrics, and render the
 * dashboard using the newly retrieved data.
 */
async function openInsights() {
    if (!pageEl) return;

    pageEl.hidden = false;
    document.body.classList.add('insights-open');
    navButton?.classList.add('insights-nav-open');
    navButton?.setAttribute('aria-current', 'page');

    await loadMetrics();
    renderPage();
}


/*
 * Hide Insights, restore the normal navigation appearance, and stop any
 * active count-up animation frame.
 */
function closeInsights() {
    if (!pageEl || pageEl.hidden) return;

    pageEl.hidden = true;
    document.body.classList.remove('insights-open');

    cancelAnimationFrame(countFrame);

    navButton?.classList.remove('insights-nav-open');
    navButton?.removeAttribute('aria-current');
}


/*
 * Read both performance logs from the Go backend.
 * If the page is opened without Wails bindings, keep the datasets empty
 * instead of attempting unavailable backend calls.
 */
async function loadMetrics() {
    if (!bindingsAvailable()) {
        syncRows = [];
        conflictRows = [];
        return;
    }

    try {
        // Both logs are independent, so request them at the same time.
        const [sentRows, receivedRows] = await Promise.all([
            GetSyncMetrics(),
            GetConflictMetrics(),
        ]);

        syncRows = (sentRows ?? []) as SyncRow[];
        conflictRows = (receivedRows ?? []) as ConflictRow[];

    } catch (loadError) {
        console.error('Could not read the performance logs:', loadError);

        syncRows = [];
        conflictRows = [];
    }
}


/*
 * Escape text before inserting filenames or other disk-derived values into
 * generated HTML strings.
 */
function escapeText(text: string): string {
    return text.replace(
        /[&<>"']/g,
        (character) => ({
            '&': '&amp;',
            '<': '&lt;',
            '>': '&gt;',
            '"': '&quot;',
            "'": '&#39;',
        }[character] as string),
    );
}


/*
 * Convert a raw byte count into the compact B, KB, or MB format used by
 * Insights cards.
 */
function formatBytes(byteCount: number): string {
    if (byteCount < 1024) return `${Math.round(byteCount)} B`;
    if (byteCount < 1024 * 1024) return `${(byteCount / 1024).toFixed(1)} KB`;

    return `${(byteCount / (1024 * 1024)).toFixed(2)} MB`;
}


/*
 * Format a configured chunk size using binary KiB units when appropriate.
 */
function formatChunkSize(byteCount: number): string {
    return byteCount >= 1024
        ? `${byteCount / 1024} KiB`
        : `${byteCount} B`;
}


/*
 * Convert a backend timestamp into a short local date/time representation.
 */
function formatTime(timeText: string): string {
    const parsedTime = new Date(timeText);

    if (Number.isNaN(parsedTime.getTime())) return timeText;

    return parsedTime.toLocaleString(
        undefined,
        {
            month: 'short',
            day: 'numeric',
            hour: 'numeric',
            minute: '2-digit',
        },
    );
}


/*
 * Estimate what sending the same data as a whole file would cost by combining
 * the file payload with the logged metadata overhead.
 */
function wholeFileBytes(row: SyncRow): number {
    return row.fileSizeBytes + row.metadataBytes;
}


/*
 * Calculate the percentage of bytes saved by incremental synchronization
 * compared with sending the same file in whole-file mode.
 */
function savedPercent(row: SyncRow): number {
    const wholeBytes = wholeFileBytes(row);

    if (wholeBytes <= 0) return 0;

    return Math.max(
        0,
        (1 - row.totalBytesSent / wholeBytes) * 100,
    );
}


/*
 * Return successful incremental synchronization records only.
 * Whole-file benchmark sends and failed transfers are excluded.
 */
function chunkSyncs(): SyncRow[] {
    return syncRows.filter(
        (row) =>
            row.mode === 'incremental' &&
            row.outcome !== 'failed',
    );
}


/*
 * Return each successfully chunk-synchronized filename once, ordered from
 * the most recently encountered file backward.
 */
function sentFileNames(): string[] {
    const names: string[] = [];
    const finishedSyncs = chunkSyncs();

    for (let rowIndex = finishedSyncs.length - 1; rowIndex >= 0; rowIndex--) {
        const fileName = finishedSyncs[rowIndex].file;

        if (!names.includes(fileName)) {
            names.push(fileName);
        }
    }

    return names;
}


/*
 * Find the most recent successful incremental synchronization for a file.
 */
function latestChunkSync(fileName: string): SyncRow | undefined {
    const matchingRows = chunkSyncs().filter(
        (row) => row.file === fileName,
    );

    return matchingRows[matchingRows.length - 1];
}


/*
 * Find the latest successful whole-file benchmark send for the selected file.
 */
function latestWholeFileSend(fileName: string): SyncRow | undefined {
    const matchingRows = syncRows.filter(
        (row) =>
            row.mode === 'whole-file' &&
            row.outcome !== 'failed' &&
            row.file === fileName,
    );

    return matchingRows[matchingRows.length - 1];
}


/*
 * Generate the two SVG circles used by an animated Insights progress ring.
 * The visible arc is stored in CSS variables so the stylesheet can animate
 * it from an empty ring to the calculated fraction.
 */
function ring(
    radius: number,
    strokeWidth: number,
    fraction: number,
    gradientID: string,
    size: number,
): string {
    const circumference = 2 * Math.PI * radius;

    // Keep the requested fraction inside the valid 0-1 range.
    const arcLength =
        circumference *
        Math.min(Math.max(fraction, 0), 1);

    const center = size / 2;

    return `
        <circle cx="${center}" cy="${center}" r="${radius}" fill="none" class="ins-ring-track" stroke-width="${strokeWidth}"></circle>
        <circle cx="${center}" cy="${center}" r="${radius}" fill="none" stroke="url(#${gradientID})" stroke-width="${strokeWidth}" stroke-linecap="round"
            class="ins-ring-arc" style="--dash: ${arcLength.toFixed(1)} ${circumference.toFixed(1)}; --empty: 0 ${circumference.toFixed(1)}" transform="rotate(-90 ${center} ${center})"></circle>`;
}


/*
 * Generate an SVG linear-gradient definition for ring and chart graphics.
 */
function gradient(
    gradientID: string,
    fromColor: string,
    toColor: string,
): string {
    return `<defs><linearGradient id="${gradientID}" x1="0" y1="0" x2="1" y2="1"><stop offset="0%" stop-color="${fromColor}"></stop><stop offset="100%" stop-color="${toColor}"></stop></linearGradient></defs>`;
}


/*
 * Create a number placeholder that begins at zero and is later animated
 * toward its real value by playAnimations().
 */
function countUp(
    value: number,
    decimals: number,
    suffix = '',
): string {
    return `<span data-count="${value}" data-decimals="${decimals}" data-suffix="${escapeText(suffix)}">0${escapeText(suffix)}</span>`;
}


/*
 * Build the Data Saved card comparing incremental-transfer bytes against
 * the estimated cost of sending the same file as a whole file.
 */
function dataSavedCard(row: SyncRow): string {
    const saved = savedPercent(row);
    const wholeBytes = wholeFileBytes(row);

    /*
     * Give very small non-zero chunk transfers a minimum visible bar width
     * so they do not disappear completely in the comparison.
     */
    const sentShare = wholeBytes > 0
        ? Math.max(row.totalBytesSent / wholeBytes * 100, 1.5)
        : 0;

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


/*
 * Build the chunk visualization card.
 * Small transfers show one tile per chunk; larger files group several chunks
 * into each tile so the visualization never exceeds maxTiles.
 */
function chunkTilesCard(row: SyncRow): string {
    const chunksPerTile = Math.max(
        1,
        Math.ceil(row.totalChunks / maxTiles),
    );

    const tileCount = Math.ceil(
        row.totalChunks / chunksPerTile,
    );

    const sentTiles = row.chunksSent > 0
        ? Math.max(
            1,
            Math.round(row.chunksSent / chunksPerTile),
        )
        : 0;

    const tiles: string[] = [];


    /*
     * Sent chunks receive later animation delays so the neutral scan appears
     * first, followed by the chunks that actually crossed the network.
     */
    for (let tileIndex = 0; tileIndex < tileCount; tileIndex++) {
        const isSent = tileIndex < sentTiles;

        const delay = isSent
            ? 900 + tileIndex * Math.min(
                12,
                700 / Math.max(sentTiles, 1),
            )
            : tileIndex * (800 / tileCount);

        tiles.push(
            `<i class="ins-tile${isSent ? ' ins-tile-sent' : ''}" style="--d: ${Math.round(delay)}ms"></i>`,
        );
    }


    const tileNote = chunksPerTile > 1
        ? `1 tile = ${chunksPerTile} chunks`
        : '1 tile = 1 chunk';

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


/*
 * Build three donut charts showing the proportion of chunks transmitted,
 * total data sent, and metadata relative to the file.
 */
function shareCard(row: SyncRow): string {
    const wholeBytes = wholeFileBytes(row);

    const donuts = [
        {
            label: 'Chunks sent',
            share: row.totalChunks > 0
                ? row.chunksSent / row.totalChunks
                : 0,
            id: 'insDonutA',
            from: '#2563eb',
            to: '#1d4ed8',
        },
        {
            label: 'Data sent',
            share: wholeBytes > 0
                ? row.totalBytesSent / wholeBytes
                : 0,
            id: 'insDonutB',
            from: '#e11d48',
            to: '#be123c',
        },
        {
            label: 'Metadata',
            share: row.fileSizeBytes > 0
                ? row.metadataBytes / row.fileSizeBytes
                : 0,
            id: 'insDonutC',
            from: '#9333ea',
            to: '#4f46e5',
        },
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


/*
 * Build a trend chart from the eight most recent successful incremental
 * synchronizations, showing the percentage of data saved by each transfer.
 */
function historyCard(): string {
    const recentRows = chunkSyncs().slice(-8);

    if (recentRows.length < 2) {
        return `<section class="ins-card ins-span-5 ins-tint-purple" style="--i: 3"><div class="ins-card-head"><span>Data saved · recent syncs</span></div><p class="ins-empty">Sync a few more files to see the trend here.</p></section>`;
    }


    const lastIndex = recentRows.length - 1;

    /*
     * Convert each percentage into SVG coordinates within a 400x100 viewBox.
     * Higher savings appear closer to the top of the graph.
     */
    const points = recentRows.map(
        (row, rowIndex) => ({
            x: rowIndex / lastIndex * 400,
            y: 100 - savedPercent(row),
            row,
        }),
    );

    const linePath = points
        .map(
            (point, pointIndex) =>
                `${pointIndex === 0 ? 'M' : 'L'} ${point.x.toFixed(1)} ${point.y.toFixed(1)}`,
        )
        .join(' ');

    const areaPath =
        `${linePath} L 400 100 L 0 100 Z`;


    // Highlight the newest plotted occurrence of the file selected at the top.
    const selectedIndex = recentRows
        .map((row) => row.file)
        .lastIndexOf(selectedFile);


    const dots = points.map((point, pointIndex) => {
        const isSelected = pointIndex === selectedIndex;

        return `<i class="ins-dot${isSelected ? ' ins-dot-on' : ''}" style="left: ${(point.x / 4).toFixed(2)}%; top: ${point.y.toFixed(1)}%; --d: ${Math.round(300 + pointIndex * 150)}ms" title="${escapeText(point.row.file)}: ${savedPercent(point.row).toFixed(1)}%"></i>`;
    }).join('');


    const ticks = recentRows
        .map(
            (row) =>
                `<span title="${escapeText(row.file)}">${escapeText(shortName(row.file))}</span>`,
        )
        .join('');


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


/*
 * Shorten a filename for compact chart-axis labels while retaining the full
 * name elsewhere as a tooltip.
 */
function shortName(fileName: string): string {
    const baseName = fileName.split('/').pop() ?? fileName;

    return baseName.length > 12
        ? `${baseName.slice(0, 11)}…`
        : baseName;
}


/*
 * Build the synchronization timing card showing preparation, transfer, total
 * time, and the whole-file benchmark when one exists for the same file.
 */
function timeCard(row: SyncRow): string {
    const wholeSend = latestWholeFileSend(row.file);

    const capsules = [
        {
            label: 'Prepare',
            ms: row.prepareMs,
            kind: 'blue',
        },
        {
            label: 'Transfer',
            ms: row.transferMs,
            kind: 'blue',
        },
        {
            label: 'Total',
            ms: row.totalMs,
            kind: 'indigo',
        },
    ];


    if (wholeSend) {
        capsules.push({
            label: 'Whole file',
            ms: wholeSend.totalMs,
            kind: 'red',
        });
    }


    // Scale all capsule heights relative to the slowest displayed operation.
    const tallest = Math.max(
        ...capsules.map((capsule) => capsule.ms),
        1,
    );


    const capsuleHTML = capsules.map((capsule, capsuleIndex) => `
        <div class="ins-capsule">
            <span class="ins-capsule-value">${countUp(capsule.ms, 0, ' ms')}</span>
            <div class="ins-capsule-bar ins-cap-${capsule.kind}" style="--h: ${Math.max(capsule.ms / tallest * 100, 4).toFixed(1)}%; --d: ${capsuleIndex * 120}ms"></div>
            <span class="ins-capsule-label">${capsule.label}</span>
        </div>`).join('');


    return `
        <section class="ins-card ins-span-4 ins-tint-blue" style="--i: 4">
            <div class="ins-card-head"><span>Sync time</span><small>${wholeSend ? 'chunk sync vs whole file' : 'no whole-file send of this file yet'}</small></div>
            <div class="ins-capsules">${capsuleHTML}</div>
        </section>`;
}


/*
 * Build the detail card containing metadata size, configured chunk size,
 * measured CPU time, and disk space occupied by stored chunks.
 */
function detailsCard(row: SyncRow): string {
    const details = [
        {
            label: 'Metadata',
            value: countUp(row.metadataBytes, 0, ' B'),
            kind: 'purple',
        },
        {
            label: 'Chunk size',
            value: escapeText(formatChunkSize(row.chunkSizeBytes)),
            kind: 'blue',
        },
        {
            label: 'CPU time',
            value: countUp(
                row.cpuMs,
                row.cpuMs < 100 ? 1 : 0,
                ' ms',
            ),
            kind: 'red',
        },
        {
            label: 'Disk used by chunks',
            value: countUp(
                row.chunkStorageBytes / (1024 * 1024),
                1,
                ' MB',
            ),
            kind: 'green',
        },
    ];


    const detailHTML = details
        .map(
            (detail) =>
                `<div class="ins-detail"><i class="ins-detail-dot ins-dot-${detail.kind}"></i><span>${detail.label}</span><strong>${detail.value}</strong></div>`,
        )
        .join('');


    return `
        <section class="ins-card ins-span-3 ins-tint-teal" style="--i: 5">
            <div class="ins-card-head"><span>Sync details</span></div>
            <div class="ins-details">${detailHTML}</div>
        </section>`;
}


/*
 * Generate a repeatable fingerprint-style bar pattern used only to visualize
 * whether the base, local copy, and incoming copy are treated as the same or
 * different by the recorded conflict decision.
 */
function fingerprintBars(
    seed: number,
    colorClass: string,
    rowIndex: number,
): string {
    let pseudoRandom = seed * 9301 + 49297;
    const bars: string[] = [];


    // The deterministic sequence makes the same seed produce the same pattern.
    for (let barIndex = 0; barIndex < 32; barIndex++) {
        pseudoRandom =
            (pseudoRandom * 9301 + 49297) %
            233280;

        const barHeight =
            30 +
            Math.round(
                pseudoRandom / 233280 * 70,
            );

        bars.push(
            `<i class="${colorClass}" style="height: ${barHeight}%; --d: ${rowIndex * 220 + barIndex * 18}ms"></i>`,
        );
    }

    return bars.join('');
}


/*
 * Build the newest conflict-check visualization recorded for a file received
 * on this device.
 */
function conflictCheckCard(): string {
    const latestCheck =
        conflictRows[conflictRows.length - 1];


    if (!latestCheck) {
        return `<section class="ins-card ins-span-5 ins-tint-green ins-receiver" style="--i: 6"><div class="ins-card-head"><span>Conflict check on this device</span></div><p class="ins-empty">No files received yet. When another device sends a file here, its conflict check shows up.</p></section>`;
    }


    const decision = latestCheck.decision;
    const isConflict = decision === 'conflict';


    /*
     * The fingerprint patterns correspond to the recorded conflict result.
     * Matching seeds visually represent copies that matched during comparison.
     */
    const yourSeed =
        decision === 'accept-remote'
            ? 1
            : decision === 'in-sync'
                ? 2
                : 3;

    const incomingSeed =
        decision === 'keep-local'
            ? 1
            : 2;


    const yourTag =
        decision === 'accept-remote'
            ? ['Same as base', 'ins-tag-green']
            : decision === 'in-sync'
                ? ['Same as incoming', 'ins-tag-green']
                : ['Changed here', 'ins-tag-red'];


    const incomingTag =
        decision === 'keep-local'
            ? ['Same as base', 'ins-tag-green']
            : ['Changed on sender', 'ins-tag-blue'];


    const verdicts: Record<string, [string, string]> = {
        'conflict': [
            'CONFLICT FOUND',
            'Both copies changed. Nothing was overwritten.',
        ],
        'accept-remote': [
            'NO CONFLICT',
            'Only the sender changed it. Your copy was updated.',
        ],
        'in-sync': [
            'ALREADY IN SYNC',
            'Both copies were already the same.',
        ],
        'keep-local': [
            'KEPT YOURS',
            'Only your copy changed, so it was kept.',
        ],
    };


    const [kicker, verdictText] =
        verdicts[decision] ?? ['CHECKED', decision];


    return `
        <section class="ins-card ins-span-5 ${isConflict ? 'ins-tint-red' : 'ins-tint-green'} ins-receiver" style="--i: 6">
            <div class="ins-card-head"><span>Conflict check on this device</span><small title="${escapeText(latestCheck.file)}">${escapeText(shortName(latestCheck.file))} · ${formatBytes(latestCheck.fileSizeBytes)}</small></div>
            <div class="ins-check">
                <div class="ins-fingerprints">
                    <div class="ins-fp"><div class="ins-fp-head"><span>Base (last synced)</span><b class="ins-tag">Reference</b></div><div class="ins-fp-bars">${fingerprintBars(1, 'ins-fp-gray', 0)}</div></div>
                    <div class="ins-fp"><div class="ins-fp-head"><span>Your copy</span><b class="ins-tag ${yourTag[1]}">${yourTag[0]}</b></div><div class="ins-fp-bars">${fingerprintBars(yourSeed, yourSeed === 1 ? 'ins-fp-gray' : yourSeed === 2 ? 'ins-fp-blue' : 'ins-fp-red', 1)}</div></div>
                    <div class="ins-fp"><div class="ins-fp-head"><span>Incoming file</span><b class="ins-tag ${incomingTag[1]}">${incomingTag[0]}</b></div><div class="ins-fp-bars">${fingerprintBars(incomingSeed, incomingSeed === 1 ? 'ins-fp-gray' : 'ins-fp-blue', 2)}</div></div>
                </div>
                <div class="ins-check-side">
                    <div class="ins-stopwatch"><span>Check time</span><strong>${countUp(latestCheck.detectionMs, 3)}<small> ms</small></strong></div>
                    <div class="ins-verdict ${isConflict ? 'ins-verdict-red' : 'ins-verdict-green'}"><b>${kicker}</b><span>${verdictText}</span></div>
                </div>
            </div>
        </section>`;
}


/*
 * Group successful incremental synchronizations by chunk size and compare the
 * average percentage of transfer data saved and metadata overhead for each.
 */
function chunkSizeCard(): string {
    const groups = new Map<number, SyncRow[]>();


    // Collect all recorded incremental runs under their configured chunk size.
    for (const row of chunkSyncs()) {
        if (row.chunkSizeBytes <= 0) continue;

        groups.set(
            row.chunkSizeBytes,
            [
                ...(groups.get(row.chunkSizeBytes) ?? []),
                row,
            ],
        );
    }


    /*
     * Include both standard test sizes and any additional chunk sizes that
     * actually appear in the logs.
     */
    const sizes = [
        ...new Set([
            ...standardChunkSizes,
            ...groups.keys(),
        ]),
    ].sort(
        (first, second) => first - second,
    );


    const rowsHTML = sizes.map((chunkSize, sizeIndex) => {
        const sizeRows = groups.get(chunkSize);


        // An untested standard chunk size remains visible as a pending row.
        if (!sizeRows) {
            return `<div class="ins-size-row"><span>${formatChunkSize(chunkSize)}</span><div class="ins-size-track ins-size-pending"></div><b class="ins-muted">not run</b></div>`;
        }


        /*
         * Aggregate bytes across every run before calculating percentages.
         * This avoids giving very small test files disproportionate weight.
         */
        const bytesSent = sizeRows.reduce(
            (total, row) => total + row.totalBytesSent,
            0,
        );

        const wholeBytes = sizeRows.reduce(
            (total, row) => total + wholeFileBytes(row),
            0,
        );

        const fileBytes = sizeRows.reduce(
            (total, row) => total + row.fileSizeBytes,
            0,
        );

        const metadataBytes = sizeRows.reduce(
            (total, row) => total + row.metadataBytes,
            0,
        );


        const averageSaved = wholeBytes > 0
            ? Math.max(
                0,
                (1 - bytesSent / wholeBytes) * 100,
            )
            : 0;


        const averageMetadata = fileBytes > 0
            ? metadataBytes / fileBytes * 100
            : 0;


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


/*
 * Summarize all received-file conflict checks, including the number that
 * became actual conflicts and the average/slowest detection time.
 */
function conflictSummaryCard(): string {
    const totalChecks = conflictRows.length;

    const conflictCount = conflictRows.filter(
        (row) => row.decision === 'conflict',
    ).length;


    const averageMs = totalChecks
        ? conflictRows.reduce(
            (total, row) =>
                total + row.detectionMs,
            0,
        ) / totalChecks
        : 0;


    const slowestMs = totalChecks
        ? Math.max(
            ...conflictRows.map(
                (row) => row.detectionMs,
            ),
        )
        : 0;


    return `
        <section class="ins-card ins-span-3 ins-tint-green ins-receiver" style="--i: 8">
            <div class="ins-card-head"><span>Received files</span><small>conflict_metrics.csv</small></div>
            <div class="ins-summary">
                <div class="ins-ring-box ins-ring-small">
                    <svg width="100" height="100" viewBox="0 0 104 104" role="img" aria-label="Conflicts among received files">${gradient('insRingConflict', '#e11d48', '#9333ea')}${ring(42, 11, totalChecks ? conflictCount / totalChecks : 0, 'insRingConflict', 104)}</svg>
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


/*
 * Rebuild the complete Insights page from the currently loaded performance
 * logs and connect all controls to their corresponding actions.
 */
function renderPage() {
    if (!pageEl) return;


    const fileNames = sentFileNames();


    // Keep the selected filename valid after metrics are reloaded.
    if (!fileNames.includes(selectedFile)) {
        selectedFile = fileNames[0] ?? '';
    }


    const currentRow = selectedFile
        ? latestChunkSync(selectedFile)
        : undefined;


    const fileOptions = fileNames
        .map(
            (fileName) =>
                `<option value="${escapeText(fileName)}"${fileName === selectedFile ? ' selected' : ''}>${escapeText(fileName)}</option>`,
        )
        .join('');


    /*
     * The subtitle changes between sender performance information and the
     * number of conflict checks recorded on this receiving device.
     */
    const subtitle = currentView === 'received'
        ? `Files received on this device · ${conflictRows.length} checks logged`
        : currentRow
            ? `${escapeText(currentRow.file)} · ${formatTime(currentRow.time)}`
            : 'No chunk syncs logged yet';


    /*
     * Sender cards require a selected successful chunk-sync record.
     * Otherwise a single empty-state card explains how to generate data.
     */
    const senderCards = currentRow
        ? dataSavedCard(currentRow)
        + chunkTilesCard(currentRow)
        + shareCard(currentRow)
        + historyCard()
        + timeCard(currentRow)
        + detailsCard(currentRow)
        : `<section class="ins-card ins-span-12 ins-tint-blue" style="--i: 0"><div class="ins-card-head"><span>Nothing sent yet</span></div><p class="ins-empty">Select a file in Sync Workspace and press Sync Now. Every send is logged and shows up here.</p></section>`;


    /*
     * With fixed-size chunking, inserting data near the beginning can shift
     * every following chunk boundary. Show the explanatory notice when the
     * recorded transfer therefore sent every chunk.
     */
    const everyChunkChanged =
        currentView === 'sent' &&
        Boolean(
            currentRow &&
            currentRow.totalChunks > 1 &&
            currentRow.chunksSent >= currentRow.totalChunks,
        );


    pageEl.innerHTML = `
        <header class="ins-header">
            <div class="ins-title">
                <button id="insights-back" class="ins-icon-button" type="button" aria-label="Back to workspace"></button>
                <div><h1>Sync Insights</h1><p><i class="ins-live-dot"></i>${subtitle}</p></div>
            </div>
            <div class="ins-controls">
                <div class="ins-toggle" role="group" aria-label="Which log to show">
                    <button type="button" data-view="sent" class="${currentView === 'sent' ? 'ins-on' : ''}">Sent</button>
                    <button type="button" data-view="received" class="${currentView === 'received' ? 'ins-on' : ''}">Received</button>
                </div>
                <label class="ins-file-pick" for="insights-file">File
                    <select id="insights-file" ${fileNames.length ? '' : 'disabled'}>${fileOptions || '<option>No files yet</option>'}</select>
                </label>
                <button id="insights-refresh" class="ins-icon-button" type="button" aria-label="Reload the logs"></button>
                <button id="insights-replay" class="ins-replay" type="button">Replay</button>
            </div>
        </header>
        <div class="ins-grid${currentView === 'received' ? ' ins-view-received' : ''}">
            ${senderCards}
            ${conflictCheckCard()}
            ${chunkSizeCard()}
            ${conflictSummaryCard()}
        </div>
        <div class="ins-toast${everyChunkChanged ? ' ins-toast-show' : ''}" role="status">
            <button id="insights-toast-close" class="ins-toast-close" type="button" aria-label="Close message">×</button>
            <b>Still a work in progress</b>
            <span>Every chunk of this file changed, which happens when data is added at the start. Fixed-size chunks all shift, so nothing is saved yet. Content-defined chunking (FastCDC) is our planned fix.</span>
        </div>`;


    // Add icons after the generated page structure has been inserted.
    pageEl
        .querySelector('#insights-back')
        ?.appendChild(
            createLucideIcon(
                ArrowLeft,
                { size: 16 },
            ),
        );

    pageEl
        .querySelector('#insights-refresh')
        ?.appendChild(
            createLucideIcon(
                RefreshCw,
                { size: 15 },
            ),
        );


    // Connect the page navigation and replay controls.
    pageEl
        .querySelector('#insights-back')
        ?.addEventListener(
            'click',
            closeInsights,
        );

    pageEl
        .querySelector('#insights-replay')
        ?.addEventListener(
            'click',
            playAnimations,
        );


    pageEl
        .querySelector('#insights-toast-close')
        ?.addEventListener('click', () => {
            pageEl
                ?.querySelector('.ins-toast')
                ?.classList.remove('ins-toast-show');
        });


    /*
     * Refresh requests fresh backend logs before rebuilding the dashboard.
     */
    pageEl
        .querySelector('#insights-refresh')
        ?.addEventListener('click', async () => {
            await loadMetrics();
            renderPage();
        });


    /*
     * Selecting another file changes the sender cards to its most recent
     * successful incremental synchronization.
     */
    pageEl
        .querySelector<HTMLSelectElement>('#insights-file')
        ?.addEventListener('change', (changeEvent) => {
            selectedFile =
                (changeEvent.target as HTMLSelectElement).value;

            renderPage();
        });


    /*
     * Sent and Received reuse the same dashboard but alter which information
     * is emphasized by the corresponding CSS view state.
     */
    pageEl
        .querySelectorAll<HTMLButtonElement>('.ins-toggle button')
        .forEach((toggleButton) => {
            toggleButton.addEventListener('click', () => {
                currentView =
                    toggleButton.dataset.view === 'received'
                        ? 'received'
                        : 'sent';

                renderPage();
            });
        });


    playAnimations();
}


/*
 * Restart the dashboard transitions and animate every data-count element
 * smoothly from zero to its recorded value.
 */
function playAnimations() {
    if (!pageEl) return;


    /*
     * Removing and re-adding ins-play resets CSS transitions.
     * Reading offsetWidth forces the browser to process the reset before
     * the class is restored on the next animation frame.
     */
    pageEl.classList.remove('ins-play');

    void pageEl.offsetWidth;

    requestAnimationFrame(
        () => pageEl?.classList.add('ins-play'),
    );


    // Stop a previous count animation before starting another replay.
    cancelAnimationFrame(countFrame);

    const counters = Array.from(
        pageEl.querySelectorAll<HTMLElement>('[data-count]'),
    );

    const startTime = performance.now();
    const duration = 1600;


    /*
     * Update every animated number using an ease-out curve until the
     * configured 1.6-second animation reaches completion.
     */
    const step = (now: number) => {
        const progress = Math.min(
            (now - startTime) / duration,
            1,
        );

        const eased =
            1 - Math.pow(1 - progress, 3);


        for (const counter of counters) {
            const target =
                Number(counter.dataset.count ?? 0);

            const decimals =
                Number(counter.dataset.decimals ?? 0);

            const shownValue =
                target * eased;

            counter.textContent =
                `${shownValue.toLocaleString(
                    undefined,
                    {
                        minimumFractionDigits: decimals,
                        maximumFractionDigits: decimals,
                    },
                )}${counter.dataset.suffix ?? ''}`;
        }


        if (progress < 1) {
            countFrame =
                requestAnimationFrame(step);
        }
    };


    countFrame =
        requestAnimationFrame(step);
}