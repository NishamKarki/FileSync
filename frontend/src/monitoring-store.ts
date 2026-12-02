// Shared in-memory store for live activity feed and diagnostic system logs.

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

const MAX_MONITORING_ENTRIES = 200;
const activityBuffer: ActivityFeedEntry[] = [];
const logBuffer: SystemLogEntry[] = [];
const activitySubscribers = new Set<() => void>();
const logSubscribers = new Set<() => void>();

function currentClockLabel(): string {
    return new Date().toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
}

function broadcastActivity() {
    for (const cb of activitySubscribers) cb();
}

function broadcastLogs() {
    for (const cb of logSubscribers) cb();
}

export function appendActivityFeedEntry(source: string, message: string) {
    const cleanMsg = message.trim();
    if (!cleanMsg || cleanMsg === 'No recent activity') return;
    const head = activityBuffer[0];
    if (head && head.source === source && head.message === cleanMsg) return;

    activityBuffer.unshift({
        timestamp: currentClockLabel(),
        source,
        message: cleanMsg,
    });
    if (activityBuffer.length > MAX_MONITORING_ENTRIES) {
        activityBuffer.length = MAX_MONITORING_ENTRIES;
    }
    broadcastActivity();
}

export function clearActivityFeedEntries() {
    activityBuffer.length = 0;
    broadcastActivity();
}

export function subscribeActivityFeed(listener: () => void): () => void {
    activitySubscribers.add(listener);
    return () => {
        activitySubscribers.delete(listener);
    };
}

export function appendSystemLog(level: SystemLogLevel, message: string) {
    const cleanMsg = message.trim();
    if (!cleanMsg) return;
    const head = logBuffer[0];
    if (head && head.level === level && head.message === cleanMsg) return;

    logBuffer.unshift({
        timestamp: currentClockLabel(),
        level,
        message: cleanMsg,
    });
    if (logBuffer.length > MAX_MONITORING_ENTRIES) {
        logBuffer.length = MAX_MONITORING_ENTRIES;
    }
    broadcastLogs();
}

export function clearSystemLogEntries() {
    logBuffer.length = 0;
    broadcastLogs();
}

export function subscribeSystemLogs(listener: () => void): () => void {
    logSubscribers.add(listener);
    return () => {
        logSubscribers.delete(listener);
    };
}

function buildEmptyPlaceholder(text: string): HTMLDivElement {
    const box = document.createElement('div');
    box.className = 'activity-log-empty';
    const label = document.createElement('p');
    label.textContent = text;
    box.appendChild(label);
    return box;
}

function buildLogSpan(className: string, text: string): HTMLSpanElement {
    const el = document.createElement('span');
    el.className = className;
    el.textContent = text;
    return el;
}

export function renderActivityEntriesInto(container: HTMLElement | null, counter: HTMLElement | null) {
    if (counter) {
        const unit = activityBuffer.length === 1 ? 'event' : 'events';
        counter.textContent = `${activityBuffer.length} ${unit}`;
    }
    if (!container) return;
    container.replaceChildren();
    if (activityBuffer.length === 0) {
        container.appendChild(buildEmptyPlaceholder('No activity yet. File changes, sync transfers, and conflict detections will appear here in real time.'));
        return;
    }

    for (const item of activityBuffer) {
        const row = document.createElement('div');
        row.className = 'activity-log-row';
        row.append(
            buildLogSpan('log-timestamp', item.timestamp),
            buildLogSpan('activity-source-badge', item.source),
            buildLogSpan('log-message', item.message),
        );
        container.appendChild(row);
    }
}

export function renderSystemLogEntriesInto(
    container: HTMLElement | null,
    counter: HTMLElement | null,
    activeFilter: 'all' | SystemLogLevel,
) {
    const filtered = activeFilter === 'all'
        ? logBuffer
        : logBuffer.filter(item => item.level === activeFilter);
    if (counter) {
        const unit = filtered.length === 1 ? 'entry' : 'entries';
        counter.textContent = `${filtered.length} ${unit}`;
    }
    if (!container) return;
    container.replaceChildren();
    if (filtered.length === 0) {
        const emptyMsg = activeFilter === 'all'
            ? 'No system logs yet. Errors, warnings, and diagnostic messages will appear here.'
            : `No ${activeFilter} logs recorded.`;
        container.appendChild(buildEmptyPlaceholder(emptyMsg));
        return;
    }

    for (const item of filtered) {
        const row = document.createElement('div');
        row.className = `system-log-row log-level-${item.level}`;
        row.append(
            buildLogSpan('log-timestamp', item.timestamp),
            buildLogSpan(`log-level-badge level-${item.level}`, item.level.toUpperCase()),
            buildLogSpan('log-message', item.message),
        );
        container.appendChild(row);
    }
}
