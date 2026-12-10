// Author: Santosh Tripathee

// Sync Insights renders transfer and conflict measurements already recorded by Go.
// The selected file and direction drive the comparison cards.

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
const chunkTileLimit = 512;


/* Page state shared between rendering and user interactions. */
let insightsNavigationButton: HTMLButtonElement | null = null;
let insightsPageElement: HTMLDivElement | null = null;
let outgoingTransferRows: SyncRow[] = [];
let recordedConflictRows: ConflictRow[] = [];
let selectedInsightsView: InsightsView = 'sent';
let selectedTransferFileName = '';
let insightsCounterAnimationFrame = 0;


/*
 * Check whether Wails has mounted the generated Go bindings before attempting
 * to read backend performance logs.
 */
const insightsBindingsAvailable = () => Boolean((window as { go?: unknown }).go);


/*
 * Create the Sync Insights sidebar button and page container.
 * This is called from setupArchivePanel so main-window.ts does not need
 * another initialization path.
 */
export function setupInsightsPage() {

    // Place Sync Insights immediately underneath Archive in the sidebar.
    const insightsArchiveButton = document.querySelector<HTMLButtonElement>('#archive-button');

    if (!insightsArchiveButton || document.getElementById('insights-button')) return;


    insightsNavigationButton = document.createElement('button');
    insightsNavigationButton.id = 'insights-button';
    insightsNavigationButton.type = 'button';
    insightsNavigationButton.className = 'sidebar-action';

    // Build the insights icon slot before inserting it into the page.
    const insightsIconSlot = document.createElement('span');
    insightsIconSlot.className = 'nav-icon-slot';
    insightsIconSlot.appendChild(createLucideIcon(Activity, { size: 16 }));

    // Build the display label before inserting it into the page.
    const visibleDisplayLabel = document.createElement('span');
    visibleDisplayLabel.textContent = 'Sync Insights';

    insightsNavigationButton.append(insightsIconSlot, visibleDisplayLabel);
    insightsArchiveButton.insertAdjacentElement('afterend', insightsNavigationButton);

    // Handle click events from the insights navigation button.
    insightsNavigationButton.addEventListener('click', () => {
        void openSyncInsights();
    });


    // Insights is rendered as its own page layered over the normal workspace.
    insightsPageElement = document.createElement('div');
    insightsPageElement.id = 'insights-page';
    insightsPageElement.className = 'insights-page';
    // Update the visibility of the insights page for the current view.
    insightsPageElement.hidden = true;
    document.body.appendChild(insightsPageElement);


    // Selecting another main sidebar destination closes Insights.
    for (const insightsOtherID of [
        'sync-dashboard-tab',
        'connections-tab',
        'conflicts-button',
        'archive-button',
        'settings-button',
    ]) {
        document.getElementById(insightsOtherID)?.addEventListener('click', closeSyncInsights);
    }


    // Escape returns to the normal workspace, matching the Settings page behavior.
    document.addEventListener('keydown', (insightsKeyEvent) => {
        if (insightsKeyEvent.key === 'Escape' && insightsPageElement && !insightsPageElement.hidden) {
            closeSyncInsights();
        }
    });
}


/*
 * Open the Insights page, load the latest backend metrics, and render the
 * dashboard using the newly retrieved data.
 */
async function openSyncInsights() {
    if (!insightsPageElement) return;

    insightsPageElement.hidden = false;
    // Apply the insights open style for this state.
    document.body.classList.add('insights-open');
    insightsNavigationButton?.classList.add('insights-nav-open');
    insightsNavigationButton?.setAttribute('aria-current', 'page');

    await loadSyncMetrics();
    // Render the insights page using the current state.
    renderInsightsPage();
}


/*
 * Hide Insights, restore the normal navigation appearance, and stop any
 * active count-up animation frame.
 */
function closeSyncInsights() {
    if (!insightsPageElement || insightsPageElement.hidden) return;

    insightsPageElement.hidden = true;
    // Clear the insights open style when the state ends.
    document.body.classList.remove('insights-open');

    cancelAnimationFrame(insightsCounterAnimationFrame);

    insightsNavigationButton?.classList.remove('insights-nav-open');
    insightsNavigationButton?.removeAttribute('aria-current');
}


/*
 * Read both performance logs from the Go backend.
 * If the page is opened without Wails bindings, keep the datasets empty
 * instead of attempting unavailable backend calls.
 */
async function loadSyncMetrics() {
    if (!insightsBindingsAvailable()) {
        outgoingTransferRows = [];
        recordedConflictRows = [];
        return;
    }

    try {
        // Both logs are independent, so request them at the same time.
        const [insightsSentRows, insightsReceivedRows] = await Promise.all([
            GetSyncMetrics(),
            GetConflictMetrics(),
        ]);

        outgoingTransferRows = (insightsSentRows ?? []) as SyncRow[];
        recordedConflictRows = (insightsReceivedRows ?? []) as ConflictRow[];

    } catch (insightsLoadError) {
        console.error('Could not read the performance logs:', insightsLoadError);

        outgoingTransferRows = [];
        recordedConflictRows = [];
    }
}


/*
 * Escape text before inserting filenames or other disk-derived values into
 * generated HTML strings.
 */
function escapeHTMLText(currentDisplayText: string): string {
    return currentDisplayText.replace(
        /[&<>"']/g,
        (htmlTextCharacter) => ({
            '&': '&amp;',
            '<': '&lt;',
            '>': '&gt;',
            '"': '&quot;',
            "'": '&#39;',
        }[htmlTextCharacter] as string),
    );
}


/*
 * Convert a raw byte count into the compact B, KB, or MB format used by
 * Insights cards.
 */
function formatTransferBytes(insightsByteCount: number): string {
    if (insightsByteCount < 1024) return `${Math.round(insightsByteCount)} B`;
    if (insightsByteCount < 1024 * 1024) return `${(insightsByteCount / 1024).toFixed(1)} KB`;

    return `${(insightsByteCount / (1024 * 1024)).toFixed(2)} MB`;
}


/*
 * Format a configured chunk size using binary KiB units when appropriate.
 */
function formatChunkSize(insightsByteCount: number): string {
    return insightsByteCount >= 1024
        ? `${insightsByteCount / 1024} KiB`
        : `${insightsByteCount} B`;
}


/*
 * Convert a backend timestamp into a short local date/time representation.
 */
function formatTransferTime(insightsTimeText: string): string {
    const insightsParsedTime = new Date(insightsTimeText);

    if (Number.isNaN(insightsParsedTime.getTime())) return insightsTimeText;

    return insightsParsedTime.toLocaleString(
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
function wholeFileBytes(currentDataRow: SyncRow): number {
    return currentDataRow.fileSizeBytes + currentDataRow.metadataBytes;
}


/*
 * Calculate the percentage of bytes saved by incremental synchronization
 * compared with sending the same file in whole-file mode.
 */
function calculateSavingsPercent(currentDataRow: SyncRow): number {
    const insightsWholeBytes = wholeFileBytes(currentDataRow);

    if (insightsWholeBytes <= 0) return 0;

    return Math.max(
        0,
        (1 - currentDataRow.totalBytesSent / insightsWholeBytes) * 100,
    );
}


/*
 * Return successful incremental synchronization records only.
 * Whole-file benchmark sends and failed transfers are excluded.
 */
function listChunkSyncs(): SyncRow[] {
    return outgoingTransferRows.filter(
        (currentDataRow) =>
            currentDataRow.mode === 'incremental' &&
            currentDataRow.outcome !== 'failed',
    );
}


/*
 * Return each successfully chunk-synchronized filename once, ordered from
 * the most recently encountered file backward.
 */
function sentFileNames(): string[] {
    const fileNamesNames: string[] = [];
    const insightsFinishedSyncs = listChunkSyncs();

    for (let insightsRowIndex = insightsFinishedSyncs.length - 1; insightsRowIndex >= 0; insightsRowIndex--) {
        const workspaceFileName = insightsFinishedSyncs[insightsRowIndex].file;

        if (!fileNamesNames.includes(workspaceFileName)) {
            fileNamesNames.push(workspaceFileName);
        }
    }

    return fileNamesNames;
}


/*
 * Find the most recent successful incremental synchronization for a file.
 */
function latestChunkSync(workspaceFileName: string): SyncRow | undefined {
    const insightsMatchingRows = listChunkSyncs().filter(
        (currentDataRow) => currentDataRow.file === workspaceFileName,
    );

    return insightsMatchingRows[insightsMatchingRows.length - 1];
}


/*
 * Find the latest successful whole-file benchmark send for the selected file.
 */
function latestWholeTransfer(workspaceFileName: string): SyncRow | undefined {
    const insightsMatchingRows = outgoingTransferRows.filter(
        (currentDataRow) =>
            currentDataRow.mode === 'whole-file' &&
            currentDataRow.outcome !== 'failed' &&
            currentDataRow.file === workspaceFileName,
    );

    return insightsMatchingRows[insightsMatchingRows.length - 1];
}


/*
 * Generate the two SVG circles used by an animated Insights progress ring.
 * The visible arc is stored in CSS variables so the stylesheet can animate
 * it from an empty ring to the calculated fraction.
 */
function buildDonutRing(
    donutRingRadius: number,
    insightsStrokeWidth: number,
    donutRingFraction: number,
    insightsGradientID: string,
    currentFileSize: number,
): string {
    const donutRingCircumference = 2 * Math.PI * donutRingRadius;

    // Keep the requested fraction inside the valid 0-1 range.
    const insightsArcLength =
        donutRingCircumference *
        Math.min(Math.max(donutRingFraction, 0), 1);

    const donutRingCenter = currentFileSize / 2;

    return `
        <circle cx="${donutRingCenter}" cy="${donutRingCenter}" r="${donutRingRadius}" fill="none" class="ins-ring-track" stroke-width="${insightsStrokeWidth}"></circle>
        <circle cx="${donutRingCenter}" cy="${donutRingCenter}" r="${donutRingRadius}" fill="none" stroke="url(#${insightsGradientID})" stroke-width="${insightsStrokeWidth}" stroke-linecap="round"
            class="ins-ring-arc" style="--dash: ${insightsArcLength.toFixed(1)} ${donutRingCircumference.toFixed(1)}; --empty: 0 ${donutRingCircumference.toFixed(1)}" transform="rotate(-90 ${donutRingCenter} ${donutRingCenter})"></circle>`;
}


/*
 * Generate an SVG linear-gradient definition for ring and chart graphics.
 */
function buildChartGradient(
    insightsGradientID: string,
    insightsFromColor: string,
    insightsToColor: string,
): string {
    return `<defs><linearGradient id="${insightsGradientID}" x1="0" y1="0" x2="1" y2="1"><stop offset="0%" stop-color="${insightsFromColor}"></stop><stop offset="100%" stop-color="${insightsToColor}"></stop></linearGradient></defs>`;
}


/*
 * Create a number placeholder that begins at zero and is later animated
 * toward its real value by playAnimations().
 */
function buildCountLabel(
    currentFieldValue: number,
    countLabelDecimals: number,
    countLabelSuffix = '',
): string {
    return `<span data-count="${currentFieldValue}" data-decimals="${countLabelDecimals}" data-suffix="${escapeHTMLText(countLabelSuffix)}">0${escapeHTMLText(countLabelSuffix)}</span>`;
}


/*
 * Build the Data Saved card comparing incremental-transfer bytes against
 * the estimated cost of sending the same file as a whole file.
 */
function dataSavedCard(currentDataRow: SyncRow): string {
    const savingsPercentSaved = calculateSavingsPercent(currentDataRow);
    const insightsWholeBytes = wholeFileBytes(currentDataRow);

    /*
     * Give very small non-zero chunk transfers a minimum visible bar width
     * so they do not disappear completely in the comparison.
     */
    const insightsSentShare = insightsWholeBytes > 0
        ? Math.max(currentDataRow.totalBytesSent / insightsWholeBytes * 100, 1.5)
        : 0;

    return `
        <section class="ins-card ins-span-3 ins-tint-blue" style="--i: 0">
            <div class="ins-card-head"><span>Data saved</span><span class="ins-pill ins-pill-blue">vs whole file</span></div>
            <div class="ins-ring-box">
                <svg width="112" height="112" viewBox="0 0 128 128" role="img" aria-label="Data saved">${buildChartGradient('insRingSaved', '#2563eb', '#e11d48')}${buildDonutRing(54, 13, savingsPercentSaved / 100, 'insRingSaved', 128)}</svg>
                <div class="ins-ring-label"><strong>${buildCountLabel(savingsPercentSaved, 1, '%')}</strong><small>less data</small></div>
            </div>
            <div class="ins-bars">
                <div class="ins-bar-row"><span>Chunk sync</span><b class="ins-blue">${formatTransferBytes(currentDataRow.totalBytesSent)}</b></div>
                <div class="ins-bar-track"><div class="ins-bar-fill ins-fill-blue" style="--w: ${insightsSentShare.toFixed(1)}%"></div></div>
                <div class="ins-bar-row"><span>Whole file</span><b class="ins-red">${formatTransferBytes(insightsWholeBytes)}</b></div>
                <div class="ins-bar-track"><div class="ins-bar-fill ins-fill-red" style="--w: 100%"></div></div>
            </div>
        </section>`;
}


/*
 * Build the chunk visualization card.
 * Small transfers show one tile per chunk; larger files group several chunks
 * into each tile so the visualization never exceeds maxTiles.
 */
function chunkTilesCard(currentDataRow: SyncRow): string {
    const chunksPerTile = Math.max(
        1,
        Math.ceil(currentDataRow.totalChunks / chunkTileLimit),
    );

    const insightsTileCount = Math.ceil(
        currentDataRow.totalChunks / chunksPerTile,
    );

    const insightsSentTiles = currentDataRow.chunksSent > 0
        ? Math.max(
            1,
            Math.round(currentDataRow.chunksSent / chunksPerTile),
        )
        : 0;

    const tilesCardTiles: string[] = [];


    /*
     * Sent chunks receive later animation delays so the neutral scan appears
     * first, followed by the chunks that actually crossed the network.
     */
    for (let insightsTileIndex = 0; insightsTileIndex < insightsTileCount; insightsTileIndex++) {
        const insightsIsSent = insightsTileIndex < insightsSentTiles;

        const tilesCardDelay = insightsIsSent
            ? 900 + insightsTileIndex * Math.min(
                12,
                700 / Math.max(insightsSentTiles, 1),
            )
            : insightsTileIndex * (800 / insightsTileCount);

        tilesCardTiles.push(
            `<i class="ins-tile${insightsIsSent ? ' ins-tile-sent' : ''}" style="--d: ${Math.round(tilesCardDelay)}ms"></i>`,
        );
    }


    const insightsTileNote = chunksPerTile > 1
        ? `1 tile = ${chunksPerTile} chunks`
        : '1 tile = 1 chunk';

    return `
        <section class="ins-card ins-span-5 ins-tint-indigo" style="--i: 1">
            <div class="ins-card-head"><span>Chunks sent <small>· ${insightsTileNote} of ${formatChunkSize(currentDataRow.chunkSizeBytes)}</small></span>
                <span class="ins-legend"><i class="ins-key"></i>Skipped<i class="ins-key ins-key-sent"></i>Sent</span></div>
            <div class="ins-tiles-box"><div class="ins-tiles">${tilesCardTiles.join('')}</div></div>
            <div class="ins-stat-row">
                <div class="ins-stat ins-stat-blue"><strong>${buildCountLabel(currentDataRow.chunksSent, 0)}</strong><span>sent</span></div>
                <div class="ins-stat ins-stat-indigo"><strong>${buildCountLabel(Math.max(currentDataRow.totalChunks - currentDataRow.chunksSent, 0), 0)}</strong><span>skipped</span></div>
                <div class="ins-stat ins-stat-red"><strong>${buildCountLabel(currentDataRow.totalChunks, 0)}</strong><span>total</span></div>
            </div>
        </section>`;
}


/*
 * Build three donut charts showing the proportion of chunks transmitted,
 * total data sent, and metadata relative to the file.
 */
function buildShareCard(currentDataRow: SyncRow): string {
    const insightsWholeBytes = wholeFileBytes(currentDataRow);

    const shareCardDonuts = [
        {
            label: 'Chunks sent',
            share: currentDataRow.totalChunks > 0
                ? currentDataRow.chunksSent / currentDataRow.totalChunks
                : 0,
            // Keep the identifier used to match this entry later.
            id: 'insDonutA',
            from: '#2563eb',
            to: '#1d4ed8',
        },
        {
            label: 'Data sent',
            share: insightsWholeBytes > 0
                ? currentDataRow.totalBytesSent / insightsWholeBytes
                : 0,
            id: 'insDonutB',
            from: '#e11d48',
            to: '#be123c',
        },
        {
            label: 'Metadata',
            share: currentDataRow.fileSizeBytes > 0
                ? currentDataRow.metadataBytes / currentDataRow.fileSizeBytes
                : 0,
            id: 'insDonutC',
            from: '#9333ea',
            to: '#4f46e5',
        },
    ];


    const insightsDonutHTML = shareCardDonuts.map((shareCardDonut) => `
        <div class="ins-donut">
            <div class="ins-donut-ring">
                <svg width="92" height="92" viewBox="0 0 92 92" role="img" aria-label="${shareCardDonut.label}">${buildChartGradient(shareCardDonut.id, shareCardDonut.from, shareCardDonut.to)}${buildDonutRing(36, 9, Math.max(shareCardDonut.share, 0.012), shareCardDonut.id, 92)}</svg>
                <strong>${buildCountLabel(shareCardDonut.share * 100, shareCardDonut.share < 0.1 ? 1 : 0, '%')}</strong>
            </div>
            <span>${shareCardDonut.label}</span>
        </div>`).join('');

    return `
        <section class="ins-card ins-span-4 ins-tint-red" style="--i: 2">
            <div class="ins-card-head"><span>Share of the file</span></div>
            <div class="ins-donuts">${insightsDonutHTML}</div>
        </section>`;
}


/*
 * Build a trend chart from the eight most recent successful incremental
 * synchronizations, showing the percentage of data saved by each transfer.
 */
function buildHistoryCard(): string {
    const insightsRecentRows = listChunkSyncs().slice(-8);

    if (insightsRecentRows.length < 2) {
        return `<section class="ins-card ins-span-5 ins-tint-purple" style="--i: 3"><div class="ins-card-head"><span>Data saved · recent syncs</span></div><p class="ins-empty">Sync a few more files to see the trend here.</p></section>`;
    }


    const insightsLastIndex = insightsRecentRows.length - 1;

    /*
     * Convert each percentage into SVG coordinates within a 400x100 viewBox.
     * Higher savings appear closer to the top of the graph.
     */
    const historyCardPoints = insightsRecentRows.map(
        (currentDataRow, insightsRowIndex) => ({
            x: insightsRowIndex / insightsLastIndex * 400,
            y: 100 - calculateSavingsPercent(currentDataRow),
            row: currentDataRow,
        }),
    );

    const insightsLinePath = historyCardPoints
        .map(
            (historyCardPoint, insightsPointIndex) =>
                `${insightsPointIndex === 0 ? 'M' : 'L'} ${historyCardPoint.x.toFixed(1)} ${historyCardPoint.y.toFixed(1)}`,
        )
        .join(' ');

    const insightsAreaPath =
        `${insightsLinePath} L 400 100 L 0 100 Z`;


    // Highlight the newest plotted occurrence of the file selected at the top.
    const insightsSelectedIndex = insightsRecentRows
        .map((historyCardRow) => historyCardRow.file)
        .lastIndexOf(selectedTransferFileName);


    const historyCardDots = historyCardPoints.map((insightsPointValue, benchmarkPointIndex) => {
        const insightsIsSelected = benchmarkPointIndex === insightsSelectedIndex;

        return `<i class="ins-dot${insightsIsSelected ? ' ins-dot-on' : ''}" style="left: ${(insightsPointValue.x / 4).toFixed(2)}%; top: ${insightsPointValue.y.toFixed(1)}%; --d: ${Math.round(300 + benchmarkPointIndex * 150)}ms" title="${escapeHTMLText(insightsPointValue.row.file)}: ${calculateSavingsPercent(insightsPointValue.row).toFixed(1)}%"></i>`;
    }).join('');


    const historyCardTicks = insightsRecentRows
        .map(
            (insightsRowValue) =>
                `<span title="${escapeHTMLText(insightsRowValue.file)}">${escapeHTMLText(shortenFileName(insightsRowValue.file))}</span>`,
        )
        .join('');


    return `
        <section class="ins-card ins-span-5 ins-tint-purple" style="--i: 3">
            <div class="ins-card-head"><span>Data saved · last ${insightsRecentRows.length} syncs</span><small>${formatTransferTime(insightsRecentRows[insightsLastIndex].time)}</small></div>
            <div class="ins-chart">
                <div class="ins-axis"><span>100%</span><span>50%</span><span>0%</span></div>
                <div class="ins-plot-col">
                    <div class="ins-plot">
                        <svg viewBox="0 0 400 100" preserveAspectRatio="none" role="img" aria-label="Data saved in recent syncs">
                            <defs>
                                <linearGradient id="insLine" x1="0" y1="0" x2="1" y2="0"><stop offset="0%" stop-color="#2563eb"></stop><stop offset="55%" stop-color="#9333ea"></stop><stop offset="100%" stop-color="#e11d48"></stop></linearGradient>
                                <linearGradient id="insArea" x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stop-color="#e11d48" stop-opacity="0.45"></stop><stop offset="100%" stop-color="#4f46e5" stop-opacity="0"></stop></linearGradient>
                            </defs>
                            <path class="ins-area" d="${insightsAreaPath}" fill="url(#insArea)"></path>
                            <path class="ins-line" d="${insightsLinePath}" fill="none" stroke="url(#insLine)" stroke-width="3" vector-effect="non-scaling-stroke" stroke-linecap="round" stroke-linejoin="round"></path>
                        </svg>
                        ${historyCardDots}
                    </div>
                    <div class="ins-ticks">${historyCardTicks}</div>
                </div>
            </div>
        </section>`;
}


/*
 * Shorten a filename for compact chart-axis labels while retaining the full
 * name elsewhere as a tooltip.
 */
function shortenFileName(workspaceFileName: string): string {
    const insightsBaseName = workspaceFileName.split('/').pop() ?? workspaceFileName;

    return insightsBaseName.length > 12
        ? `${insightsBaseName.slice(0, 11)}…`
        : insightsBaseName;
}


/*
 * Build the synchronization timing card showing preparation, transfer, total
 * time, and the whole-file benchmark when one exists for the same file.
 */
function buildTimeCard(currentDataRow: SyncRow): string {
    const insightsWholeSend = latestWholeTransfer(currentDataRow.file);

    const timeCardCapsules = [
        {
            label: 'Prepare',
            ms: currentDataRow.prepareMs,
            // Identify which status or action this entry represents.
            kind: 'blue',
        },
        {
            label: 'Transfer',
            ms: currentDataRow.transferMs,
            kind: 'blue',
        },
        {
            label: 'Total',
            ms: currentDataRow.totalMs,
            kind: 'indigo',
        },
    ];


    if (insightsWholeSend) {
        timeCardCapsules.push({
            label: 'Whole file',
            ms: insightsWholeSend.totalMs,
            kind: 'red',
        });
    }


    // Scale all capsule heights relative to the slowest displayed operation.
    const timeCardTallest = Math.max(
        ...timeCardCapsules.map((timeCardCapsule) => timeCardCapsule.ms),
        1,
    );


    const insightsCapsuleHTML = timeCardCapsules.map((insightsCapsuleValue, insightsCapsuleIndex) => `
        <div class="ins-capsule">
            <span class="ins-capsule-value">${buildCountLabel(insightsCapsuleValue.ms, 0, ' ms')}</span>
            <div class="ins-capsule-bar ins-cap-${insightsCapsuleValue.kind}" style="--h: ${Math.max(insightsCapsuleValue.ms / timeCardTallest * 100, 4).toFixed(1)}%; --d: ${insightsCapsuleIndex * 120}ms"></div>
            <span class="ins-capsule-label">${insightsCapsuleValue.label}</span>
        </div>`).join('');


    return `
        <section class="ins-card ins-span-4 ins-tint-blue" style="--i: 4">
            <div class="ins-card-head"><span>Sync time</span><small>${insightsWholeSend ? 'chunk sync vs whole file' : 'no whole-file send of this file yet'}</small></div>
            <div class="ins-capsules">${insightsCapsuleHTML}</div>
        </section>`;
}


/*
 * Build the detail card containing metadata size, configured chunk size,
 * measured CPU time, and disk space occupied by stored chunks.
 */
function buildDetailsCard(currentDataRow: SyncRow): string {
    const currentItemDetails = [
        {
            label: 'Metadata',
            value: buildCountLabel(currentDataRow.metadataBytes, 0, ' B'),
            kind: 'purple',
        },
        {
            label: 'Chunk size',
            value: escapeHTMLText(formatChunkSize(currentDataRow.chunkSizeBytes)),
            kind: 'blue',
        },
        {
            label: 'CPU time',
            value: buildCountLabel(
                currentDataRow.cpuMs,
                currentDataRow.cpuMs < 100 ? 1 : 0,
                ' ms',
            ),
            kind: 'red',
        },
        {
            label: 'Disk used by chunks',
            value: buildCountLabel(
                currentDataRow.chunkStorageBytes / (1024 * 1024),
                1,
                ' MB',
            ),
            kind: 'green',
        },
    ];


    const insightsDetailHTML = currentItemDetails
        .map(
            (detailsCardDetail) =>
                `<div class="ins-detail"><i class="ins-detail-dot ins-dot-${detailsCardDetail.kind}"></i><span>${detailsCardDetail.label}</span><strong>${detailsCardDetail.value}</strong></div>`,
        )
        .join('');


    return `
        <section class="ins-card ins-span-3 ins-tint-teal" style="--i: 5">
            <div class="ins-card-head"><span>Sync details</span></div>
            <div class="ins-details">${insightsDetailHTML}</div>
        </section>`;
}


/*
 * Generate a repeatable fingerprint-style bar pattern used only to visualize
 * whether the base, local copy, and incoming copy are treated as the same or
 * different by the recorded conflict decision.
 */
function buildFingerprintBars(
    fingerprintBarsSeed: number,
    insightsColorClass: string,
    insightsRowIndex: number,
): string {
    let insightsPseudoRandom = fingerprintBarsSeed * 9301 + 49297;
    const fingerprintBarsBars: string[] = [];


    // The deterministic sequence makes the same seed produce the same pattern.
    for (let insightsBarIndex = 0; insightsBarIndex < 32; insightsBarIndex++) {
        insightsPseudoRandom =
            (insightsPseudoRandom * 9301 + 49297) %
            233280;

        const insightsBarHeight =
            30 +
            Math.round(
                insightsPseudoRandom / 233280 * 70,
            );

        fingerprintBarsBars.push(
            `<i class="${insightsColorClass}" style="height: ${insightsBarHeight}%; --d: ${insightsRowIndex * 220 + insightsBarIndex * 18}ms"></i>`,
        );
    }

    return fingerprintBarsBars.join('');
}


/*
 * Build the newest conflict-check visualization recorded for a file received
 * on this device.
 */
function conflictCheckCard(): string {
    const insightsLatestCheck =
        recordedConflictRows[recordedConflictRows.length - 1];


    if (!insightsLatestCheck) {
        return `<section class="ins-card ins-span-5 ins-tint-green ins-receiver" style="--i: 6"><div class="ins-card-head"><span>Conflict check on this device</span></div><p class="ins-empty">No files received yet. When another device sends a file here, its conflict check shows up.</p></section>`;
    }


    const checkCardDecision = insightsLatestCheck.decision;
    const insightsIsConflict = checkCardDecision === 'conflict';


    /*
     * The fingerprint patterns correspond to the recorded conflict result.
     * Matching seeds visually represent copies that matched during comparison.
     */
    const insightsYourSeed =
        checkCardDecision === 'accept-remote'
            ? 1
            : checkCardDecision === 'in-sync'
                ? 2
                : 3;

    const insightsIncomingSeed =
        checkCardDecision === 'keep-local'
            ? 1
            : 2;


    const insightsYourTag =
        checkCardDecision === 'accept-remote'
            ? ['Same as base', 'ins-tag-green']
            : checkCardDecision === 'in-sync'
                ? ['Same as incoming', 'ins-tag-green']
                : ['Changed here', 'ins-tag-red'];


    const insightsIncomingTag =
        checkCardDecision === 'keep-local'
            ? ['Same as base', 'ins-tag-green']
            : ['Changed on sender', 'ins-tag-blue'];


    // Group the values that describe the check card verdicts.
    const checkCardVerdicts: Record<string, [string, string]> = {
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


    const [checkCardKicker, insightsVerdictText] =
        checkCardVerdicts[checkCardDecision] ?? ['CHECKED', checkCardDecision];


    return `
        <section class="ins-card ins-span-5 ${insightsIsConflict ? 'ins-tint-red' : 'ins-tint-green'} ins-receiver" style="--i: 6">
            <div class="ins-card-head"><span>Conflict check on this device</span><small title="${escapeHTMLText(insightsLatestCheck.file)}">${escapeHTMLText(shortenFileName(insightsLatestCheck.file))} · ${formatTransferBytes(insightsLatestCheck.fileSizeBytes)}</small></div>
            <div class="ins-check">
                <div class="ins-fingerprints">
                    <div class="ins-fp"><div class="ins-fp-head"><span>Base (last synced)</span><b class="ins-tag">Reference</b></div><div class="ins-fp-bars">${buildFingerprintBars(1, 'ins-fp-gray', 0)}</div></div>
                    <div class="ins-fp"><div class="ins-fp-head"><span>Your copy</span><b class="ins-tag ${insightsYourTag[1]}">${insightsYourTag[0]}</b></div><div class="ins-fp-bars">${buildFingerprintBars(insightsYourSeed, insightsYourSeed === 1 ? 'ins-fp-gray' : insightsYourSeed === 2 ? 'ins-fp-blue' : 'ins-fp-red', 1)}</div></div>
                    <div class="ins-fp"><div class="ins-fp-head"><span>Incoming file</span><b class="ins-tag ${insightsIncomingTag[1]}">${insightsIncomingTag[0]}</b></div><div class="ins-fp-bars">${buildFingerprintBars(insightsIncomingSeed, insightsIncomingSeed === 1 ? 'ins-fp-gray' : 'ins-fp-blue', 2)}</div></div>
                </div>
                <div class="ins-check-side">
                    <div class="ins-stopwatch"><span>Check time</span><strong>${buildCountLabel(insightsLatestCheck.detectionMs, 3)}<small> ms</small></strong></div>
                    <div class="ins-verdict ${insightsIsConflict ? 'ins-verdict-red' : 'ins-verdict-green'}"><b>${checkCardKicker}</b><span>${insightsVerdictText}</span></div>
                </div>
            </div>
        </section>`;
}


/*
 * Group successful incremental synchronizations by chunk size and compare the
 * average percentage of transfer data saved and metadata overhead for each.
 */
function chunkSizeCard(): string {
    const sizeCardGroups = new Map<number, SyncRow[]>();


    // Collect all recorded incremental runs under their configured chunk size.
    for (const currentDataRow of listChunkSyncs()) {
        if (currentDataRow.chunkSizeBytes <= 0) continue;

        sizeCardGroups.set(
            currentDataRow.chunkSizeBytes,
            [
                ...(sizeCardGroups.get(currentDataRow.chunkSizeBytes) ?? []),
                currentDataRow,
            ],
        );
    }


    /*
     * Include both standard test sizes and any additional chunk sizes that
     * actually appear in the logs.
     */
    const sizeCardSizes = [
        ...new Set([
            ...standardChunkSizes,
            ...sizeCardGroups.keys(),
        ]),
    ].sort(
        (sizeCardFirst, sizeCardSecond) => sizeCardFirst - sizeCardSecond,
    );


    const insightsRowsHTML = sizeCardSizes.map((configuredChunkSize, insightsSizeIndex) => {
        const insightsSizeRows = sizeCardGroups.get(configuredChunkSize);


        // An untested standard chunk size remains visible as a pending row.
        if (!insightsSizeRows) {
            return `<div class="ins-size-row"><span>${formatChunkSize(configuredChunkSize)}</span><div class="ins-size-track ins-size-pending"></div><b class="ins-muted">not run</b></div>`;
        }


        /*
         * Aggregate bytes across every run before calculating percentages.
         * This avoids giving very small test files disproportionate weight.
         */
        const insightsBytesSent = insightsSizeRows.reduce(
            (sizeCardTotal, sizeCardRow) => sizeCardTotal + sizeCardRow.totalBytesSent,
            0,
        );

        const insightsWholeBytes = insightsSizeRows.reduce(
            (insightsTotalValue, insightsRowValue) => insightsTotalValue + wholeFileBytes(insightsRowValue),
            0,
        );

        const insightsFileBytes = insightsSizeRows.reduce(
            (benchmarkTotalValue, benchmarkRowValue) => benchmarkTotalValue + benchmarkRowValue.fileSizeBytes,
            0,
        );

        const insightsMetadataBytes = insightsSizeRows.reduce(
            (transferTotalValue, transferRowValue) => transferTotalValue + transferRowValue.metadataBytes,
            0,
        );


        const insightsAverageSaved = insightsWholeBytes > 0
            ? Math.max(
                0,
                (1 - insightsBytesSent / insightsWholeBytes) * 100,
            )
            : 0;


        const insightsAverageMetadata = insightsFileBytes > 0
            ? insightsMetadataBytes / insightsFileBytes * 100
            : 0;


        return `<div class="ins-size-row" title="${insightsSizeRows.length} syncs · metadata ${insightsAverageMetadata.toFixed(1)}% of the file"><span>${formatChunkSize(configuredChunkSize)}</span>
            <div class="ins-size-track"><div class="ins-size-fill ${insightsSizeIndex % 2 ? 'ins-fill-red' : 'ins-fill-blue'}" style="--w: ${Math.max(insightsAverageSaved, 2).toFixed(1)}%; --d: ${insightsSizeIndex * 120}ms"></div></div>
            <b>${insightsAverageSaved.toFixed(0)}% · ${insightsAverageMetadata.toFixed(1)}%</b></div>`;
    }).join('');


    return `
        <section class="ins-card ins-span-4 ins-tint-purple" style="--i: 7">
            <div class="ins-card-head"><span>Chunk size comparison</span><small>avg saved · metadata</small></div>
            <div class="ins-sizes">${insightsRowsHTML}</div>
        </section>`;
}


/*
 * Summarize all received-file conflict checks, including the number that
 * became actual conflicts and the average/slowest detection time.
 */
function conflictSummaryCard(): string {
    const insightsTotalChecks = recordedConflictRows.length;

    const insightsConflictCount = recordedConflictRows.filter(
        (currentDataRow) => currentDataRow.decision === 'conflict',
    ).length;


    const insightsAverageMs = insightsTotalChecks
        ? recordedConflictRows.reduce(
            (summaryCardTotal, summaryCardRow) =>
                summaryCardTotal + summaryCardRow.detectionMs,
            0,
        ) / insightsTotalChecks
        : 0;


    const insightsSlowestMs = insightsTotalChecks
        ? Math.max(
            ...recordedConflictRows.map(
                (insightsRowValue) => insightsRowValue.detectionMs,
            ),
        )
        : 0;


    return `
        <section class="ins-card ins-span-3 ins-tint-green ins-receiver" style="--i: 8">
            <div class="ins-card-head"><span>Received files</span><small>conflict_metrics.csv</small></div>
            <div class="ins-summary">
                <div class="ins-ring-box ins-ring-small">
                    <svg width="100" height="100" viewBox="0 0 104 104" role="img" aria-label="Conflicts among received files">${buildChartGradient('insRingConflict', '#e11d48', '#9333ea')}${buildDonutRing(42, 11, insightsTotalChecks ? insightsConflictCount / insightsTotalChecks : 0, 'insRingConflict', 104)}</svg>
                    <div class="ins-ring-label"><strong>${buildCountLabel(insightsConflictCount, 0)}</strong><small>of ${insightsTotalChecks}</small></div>
                </div>
                <div class="ins-summary-text">
                    <span>conflicts</span>
                    <div><small>Average check</small><b>${buildCountLabel(insightsAverageMs, 3, ' ms')}</b></div>
                    <div><small>Slowest check</small><b>${buildCountLabel(insightsSlowestMs, 3, ' ms')}</b></div>
                </div>
            </div>
        </section>`;
}


/*
 * Rebuild the complete Insights page from the currently loaded performance
 * logs and connect all controls to their corresponding actions.
 */
function renderInsightsPage() {
    if (!insightsPageElement) return;


    const insightsFileNames = sentFileNames();


    // Keep the selected filename valid after metrics are reloaded.
    if (!insightsFileNames.includes(selectedTransferFileName)) {
        selectedTransferFileName = insightsFileNames[0] ?? '';
    }


    const insightsCurrentRow = selectedTransferFileName
        ? latestChunkSync(selectedTransferFileName)
        : undefined;


    const insightsFileOptions = insightsFileNames
        .map(
            (workspaceFileName) =>
                `<option value="${escapeHTMLText(workspaceFileName)}"${workspaceFileName === selectedTransferFileName ? ' selected' : ''}>${escapeHTMLText(workspaceFileName)}</option>`,
        )
        .join('');


    /*
     * The subtitle changes between sender performance information and the
     * number of conflict checks recorded on this receiving device.
     */
    const insightsPageSubtitle = selectedInsightsView === 'received'
        ? `Files received on this device · ${recordedConflictRows.length} checks logged`
        : insightsCurrentRow
            ? `${escapeHTMLText(insightsCurrentRow.file)} · ${formatTransferTime(insightsCurrentRow.time)}`
            : 'No chunk syncs logged yet';


    /*
     * Sender cards require a selected successful chunk-sync record.
     * Otherwise a single empty-state card explains how to generate data.
     */
    const insightsSenderCards = insightsCurrentRow
        ? dataSavedCard(insightsCurrentRow)
        + chunkTilesCard(insightsCurrentRow)
        + buildShareCard(insightsCurrentRow)
        + buildHistoryCard()
        + buildTimeCard(insightsCurrentRow)
        + buildDetailsCard(insightsCurrentRow)
        : `<section class="ins-card ins-span-12 ins-tint-blue" style="--i: 0"><div class="ins-card-head"><span>Nothing sent yet</span></div><p class="ins-empty">Select a file in Sync Workspace and press Sync Now. Every send is logged and shows up here.</p></section>`;


    /*
     * With fixed-size chunking, inserting data near the beginning can shift
     * every following chunk boundary. Show the explanatory notice when the
     * recorded transfer therefore sent every chunk.
     */
    const everyChunkChanged =
        selectedInsightsView === 'sent' &&
        Boolean(
            insightsCurrentRow &&
            insightsCurrentRow.totalChunks > 1 &&
            insightsCurrentRow.chunksSent >= insightsCurrentRow.totalChunks,
        );


    insightsPageElement.innerHTML = `
        <header class="ins-header">
            <div class="ins-title">
                <button id="insights-back" class="ins-icon-button" type="button" aria-label="Back to workspace"></button>
                <div><h1>Sync Insights</h1><p><i class="ins-live-dot"></i>${insightsPageSubtitle}</p></div>
            </div>
            <div class="ins-controls">
                <div class="ins-toggle" role="group" aria-label="Which log to show">
                    <button type="button" data-view="sent" class="${selectedInsightsView === 'sent' ? 'ins-on' : ''}">Sent</button>
                    <button type="button" data-view="received" class="${selectedInsightsView === 'received' ? 'ins-on' : ''}">Received</button>
                </div>
                <label class="ins-file-pick" for="insights-file">File
                    <select id="insights-file" ${insightsFileNames.length ? '' : 'disabled'}>${insightsFileOptions || '<option>No files yet</option>'}</select>
                </label>
                <button id="insights-refresh" class="ins-icon-button" type="button" aria-label="Reload the logs"></button>
                <button id="insights-replay" class="ins-replay" type="button">Replay</button>
            </div>
        </header>
        <div class="ins-grid${selectedInsightsView === 'received' ? ' ins-view-received' : ''}">
            ${insightsSenderCards}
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
    insightsPageElement
        .querySelector('#insights-back')
        ?.appendChild(
            createLucideIcon(
                ArrowLeft,
                { size: 16 },
            ),
        );

    insightsPageElement
        .querySelector('#insights-refresh')
        ?.appendChild(
            createLucideIcon(
                RefreshCw,
                { size: 15 },
            ),
        );


    // Connect the page navigation and replay controls.
    insightsPageElement
        .querySelector('#insights-back')
        ?.addEventListener(
            'click',
            closeSyncInsights,
        );

    insightsPageElement
        .querySelector('#insights-replay')
        ?.addEventListener(
            'click',
            animateInsightsCounters,
        );


    insightsPageElement
        .querySelector('#insights-toast-close')
        ?.addEventListener('click', () => {
            // Clear the ins toast show style when the state ends.
            insightsPageElement
                ?.querySelector('.ins-toast')
                ?.classList.remove('ins-toast-show');
        });


    /*
     * Refresh requests fresh backend logs before rebuilding the dashboard.
     */
    insightsPageElement
        .querySelector('#insights-refresh')
        ?.addEventListener('click', async () => {
            await loadSyncMetrics();
            // Render the insights page using the current state.
            renderInsightsPage();
        });


    /*
     * Selecting another file changes the sender cards to its most recent
     * successful incremental synchronization.
     */
    insightsPageElement
        .querySelector<HTMLSelectElement>('#insights-file')
        ?.addEventListener('change', (insightsChangeEvent) => {
            selectedTransferFileName =
                (insightsChangeEvent.target as HTMLSelectElement).value;

            renderInsightsPage();
        });


    /*
     * Sent and Received reuse the same dashboard but alter which information
     * is emphasized by the corresponding CSS view state.
     */
    insightsPageElement
        .querySelectorAll<HTMLButtonElement>('.ins-toggle button')
        .forEach((insightsToggleButton) => {
            // Handle click events from the insights toggle button.
            insightsToggleButton.addEventListener('click', () => {
                selectedInsightsView =
                    insightsToggleButton.dataset.view === 'received'
                        ? 'received'
                        : 'sent';

                // Render the insights page using the current state.
                renderInsightsPage();
            });
        });


    animateInsightsCounters();
}


/*
 * Restart the dashboard transitions and animate every data-count element
 * smoothly from zero to its recorded value.
 */
function animateInsightsCounters() {
    if (!insightsPageElement) return;


    /*
     * Removing and re-adding ins-play resets CSS transitions.
     * Reading offsetWidth forces the browser to process the reset before
     * the class is restored on the next animation frame.
     */
    insightsPageElement.classList.remove('ins-play');

    void insightsPageElement.offsetWidth;

    requestAnimationFrame(
        () => insightsPageElement?.classList.add('ins-play'),
    );


    // Stop a previous count animation before starting another replay.
    cancelAnimationFrame(insightsCounterAnimationFrame);

    const insightsCountersCounters = Array.from(
        insightsPageElement.querySelectorAll<HTMLElement>('[data-count]'),
    );

    const insightsStartTime = performance.now();
    const insightsCountersDuration = 1600;


    /*
     * Update every animated number using an ease-out curve until the
     * configured 1.6-second animation reaches completion.
     */
    const insightsCountersStep = (insightsCountersNow: number) => {
        const reportTransferProgress = Math.min(
            (insightsCountersNow - insightsStartTime) / insightsCountersDuration,
            1,
        );

        const insightsCountersEased =
            1 - Math.pow(1 - reportTransferProgress, 3);


        // Process each entry in the insights counters.
        for (const insightsCountersCounter of insightsCountersCounters) {
            const selectedTransferTarget =
                Number(insightsCountersCounter.dataset.count ?? 0);

            const insightsCountersDecimals =
                Number(insightsCountersCounter.dataset.decimals ?? 0);

            const insightsShownValue =
                selectedTransferTarget * insightsCountersEased;

            // Display the new insights counters counter text without interpreting it as markup.
            insightsCountersCounter.textContent =
                `${insightsShownValue.toLocaleString(
                    undefined,
                    {
                        minimumFractionDigits: insightsCountersDecimals,
                        maximumFractionDigits: insightsCountersDecimals,
                    },
                )}${insightsCountersCounter.dataset.suffix ?? ''}`;
        }


        if (reportTransferProgress < 1) {
            insightsCounterAnimationFrame =
                requestAnimationFrame(insightsCountersStep);
        }
    };


    insightsCounterAnimationFrame =
        requestAnimationFrame(insightsCountersStep);
}