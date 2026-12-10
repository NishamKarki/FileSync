// Shared in-memory ring buffers and DOM renderers for real-time workspace
// activity and diagnostic system logs across FileSync pages.

export type SystemLogLevel = 'info' | 'warn' | 'error';

export interface ActivityFeedEntry {
    timestamp: string;
    source: string;
    message: string;
}

export interface SystemLogEntry {
    timestamp: string;
    level: SystemLogLevel;
    message: string;
}

const maxHistoryEntries = 200;
const activityEntryQueue: ActivityFeedEntry[] = [];
const systemLogQueue: SystemLogEntry[] = [];
const activitySubscriberSet = new Set<() => void>();
const logSubscriberSet = new Set<() => void>();

/**
 * Formats the current local clock time as HH:MM:SS for log rows.
 */
function formatLocalClock(): string {
    return new Date().toLocaleTimeString([], {
        hour: '2-digit',
        minute: '2-digit',
        second: '2-digit',
    });
}

/**
 * Prepends itemToStore to targetRingList and trims any entries past maxHistoryEntries.
 */
function pushBoundedEntry<RowType>(targetRingList: RowType[], itemToStore: RowType): void {
    targetRingList.unshift(itemToStore);
    if (targetRingList.length > maxHistoryEntries) {
        targetRingList.length = maxHistoryEntries;
    }
}

/**
 * Creates a single styled span cell for activity or system-log rows.
 */
function makeRowCellSpan(cssClassName: string, cellTextVal: string): HTMLSpanElement {
    const cellSpanEl = document.createElement('span');
    cellSpanEl.className = cssClassName;
    cellSpanEl.textContent = cellTextVal;
    return cellSpanEl;
}

/**
 * Creates the shared empty-state placeholder element for monitoring lists.
 */
function makeEmptyNoticeEl(emptyMessageText: string): HTMLDivElement {
    const wrapperDivEl = document.createElement('div');
    wrapperDivEl.className = 'activity-log-empty';
    const noticeParaEl = document.createElement('p');
    noticeParaEl.textContent = emptyMessageText;
    wrapperDivEl.appendChild(noticeParaEl);
    return wrapperDivEl;
}

function broadcastActivityChange(): void {
    for (const listenerFn of activitySubscriberSet) {
        listenerFn();
    }
}

function broadcastLogChange(): void {
    for (const listenerFn of logSubscriberSet) {
        listenerFn();
    }
}

/**
 * Records a live activity event if non-empty and not an immediate duplicate.
 */
export function appendActivityFeedEntry(originSourceName: string, eventDetailText: string): void {
    const trimmedDetail = eventDetailText.trim();
    if (!trimmedDetail || trimmedDetail === 'No recent activity') {
        return;
    }

    const headActivityRow = activityEntryQueue[0];
    if (headActivityRow && headActivityRow.source === originSourceName && headActivityRow.message === trimmedDetail) {
        return;
    }

    pushBoundedEntry(activityEntryQueue, {
        timestamp: formatLocalClock(),
        source: originSourceName,
        message: trimmedDetail,
    });
    broadcastActivityChange();
}

/**
 * Clears all stored live activity entries and notifies subscribed views.
 */
export function clearActivityFeedEntries(): void {
    activityEntryQueue.length = 0;
    broadcastActivityChange();
}

/**
 * Subscribes listenerFn to live activity updates and returns an unsubscribe hook.
 */
export function subscribeActivityFeed(listenerFn: () => void): () => void {
    activitySubscriberSet.add(listenerFn);
    return () => {
        activitySubscriberSet.delete(listenerFn);
    };
}

/**
 * Records a diagnostic log entry if non-empty and not an adjacent duplicate.
 */
export function appendSystemLog(severityLevelTag: SystemLogLevel, logDetailText: string): void {
    const trimmedDetail = logDetailText.trim();
    if (!trimmedDetail) {
        return;
    }

    const headLogRow = systemLogQueue[0];
    if (headLogRow && headLogRow.level === severityLevelTag && headLogRow.message === trimmedDetail) {
        return;
    }

    pushBoundedEntry(systemLogQueue, {
        timestamp: formatLocalClock(),
        level: severityLevelTag,
        message: trimmedDetail,
    });
    broadcastLogChange();
}

/**
 * Clears all stored diagnostic logs and notifies subscribed views.
 */
export function clearSystemLogEntries(): void {
    systemLogQueue.length = 0;
    broadcastLogChange();
}

/**
 * Subscribes listenerFn to diagnostic log updates and returns an unsubscribe hook.
 */
export function subscribeSystemLogs(listenerFn: () => void): () => void {
    logSubscriberSet.add(listenerFn);
    return () => {
        logSubscriberSet.delete(listenerFn);
    };
}

/**
 * Renders the activity feed buffer into listHostEl and updates countBadgeEl.
 */
export function renderActivityEntriesInto(
    listHostEl: HTMLElement | null,
    countBadgeEl: HTMLElement | null,
): void {
    if (countBadgeEl) {
        const unitWord = activityEntryQueue.length === 1 ? 'event' : 'events';
        countBadgeEl.textContent = `${activityEntryQueue.length} ${unitWord}`;
    }
    if (!listHostEl) {
        return;
    }

    listHostEl.replaceChildren();
    if (activityEntryQueue.length === 0) {
        listHostEl.appendChild(
            makeEmptyNoticeEl('No activity yet. File changes, sync transfers, and conflict detections will appear here in real time.'),
        );
        return;
    }

    for (const feedItem of activityEntryQueue) {
        const rowDivEl = document.createElement('div');
        rowDivEl.className = 'activity-log-row';
        rowDivEl.append(
            makeRowCellSpan('log-timestamp', feedItem.timestamp),
            makeRowCellSpan('activity-source-badge', feedItem.source),
            makeRowCellSpan('log-message', feedItem.message),
        );
        listHostEl.appendChild(rowDivEl);
    }
}

/**
 * Renders filtered system logs into listHostEl and updates countBadgeEl.
 */
export function renderSystemLogEntriesInto(
    listHostEl: HTMLElement | null,
    countBadgeEl: HTMLElement | null,
    activeLevelFilter: 'all' | SystemLogLevel,
): void {
    const visibleLogRows = activeLevelFilter === 'all'
        ? systemLogQueue
        : systemLogQueue.filter(logItem => logItem.level === activeLevelFilter);

    if (countBadgeEl) {
        const unitWord = visibleLogRows.length === 1 ? 'entry' : 'entries';
        countBadgeEl.textContent = `${visibleLogRows.length} ${unitWord}`;
    }
    if (!listHostEl) {
        return;
    }

    listHostEl.replaceChildren();
    if (visibleLogRows.length === 0) {
        const emptyText = activeLevelFilter === 'all'
            ? 'No system logs yet. Errors, warnings, and diagnostic messages will appear here.'
            : `No ${activeLevelFilter} logs recorded.`;
        listHostEl.appendChild(makeEmptyNoticeEl(emptyText));
        return;
    }

    for (const logItem of visibleLogRows) {
        const rowDivEl = document.createElement('div');
        rowDivEl.className = `system-log-row log-level-${logItem.level}`;
        rowDivEl.append(
            makeRowCellSpan('log-timestamp', logItem.timestamp),
            makeRowCellSpan(`log-level-badge level-${logItem.level}`, logItem.level.toUpperCase()),
            makeRowCellSpan('log-message', logItem.message),
        );
        listHostEl.appendChild(rowDivEl);
    }
}
