// Shared live activity and system log store used by both the main Monitoring panels and Settings.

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
const activityFeedEntries: ActivityFeedEntry[] = [];
const systemLogEntries: SystemLogEntry[] = [];
const activityListeners = new Set<() => void>();
const systemLogListeners = new Set<() => void>();

function formatLogTimestamp(): string {
    return new Date().toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
}

function notifyActivityListeners() {
    for (const listener of activityListeners) listener();
}

function notifySystemLogListeners() {
    for (const listener of systemLogListeners) listener();
}

export function getActivityFeedEntries(): readonly ActivityFeedEntry[] {
    return activityFeedEntries;
}

export function appendActivityFeedEntry(source: string, message: string) {
    const trimmed = message.trim();
    if (!trimmed || trimmed === 'No recent activity') return;
    const latest = activityFeedEntries[0];
    if (latest && latest.source === source && latest.message === trimmed) return;
    activityFeedEntries.unshift({
        timestamp: formatLogTimestamp(),
        source,
        message: trimmed,
    });
    if (activityFeedEntries.length > MAX_MONITORING_ENTRIES) {
        activityFeedEntries.length = MAX_MONITORING_ENTRIES;
    }
    notifyActivityListeners();
}

export function clearActivityFeedEntries() {
    activityFeedEntries.length = 0;
    notifyActivityListeners();
}

export function subscribeActivityFeed(listener: () => void): () => void {
    activityListeners.add(listener);
    return () => {
        activityListeners.delete(listener);
    };
}

export function getSystemLogEntries(): readonly SystemLogEntry[] {
    return systemLogEntries;
}

export function appendSystemLog(level: SystemLogLevel, message: string) {
    const trimmed = message.trim();
    if (!trimmed) return;
    const latest = systemLogEntries[0];
    if (latest && latest.level === level && latest.message === trimmed) return;
    systemLogEntries.unshift({
        timestamp: formatLogTimestamp(),
        level,
        message: trimmed,
    });
    if (systemLogEntries.length > MAX_MONITORING_ENTRIES) {
        systemLogEntries.length = MAX_MONITORING_ENTRIES;
    }
    notifySystemLogListeners();
}

export function clearSystemLogEntries() {
    systemLogEntries.length = 0;
    notifySystemLogListeners();
}

export function subscribeSystemLogs(listener: () => void): () => void {
    systemLogListeners.add(listener);
    return () => {
        systemLogListeners.delete(listener);
    };
}

export function renderActivityEntriesInto(list: HTMLElement | null, countLabel: HTMLElement | null) {
    if (countLabel) {
        countLabel.textContent = `${activityFeedEntries.length} ${activityFeedEntries.length === 1 ? 'event' : 'events'}`;
    }
    if (!list) return;
    list.replaceChildren();
    if (activityFeedEntries.length === 0) {
        const empty = document.createElement('div');
        empty.className = 'activity-log-empty';
        const emptyText = document.createElement('p');
        emptyText.textContent = 'No activity yet. File changes, sync transfers, and conflict detections will appear here in real time.';
        empty.appendChild(emptyText);
        list.appendChild(empty);
        return;
    }
    for (const entry of activityFeedEntries) {
        const row = document.createElement('div');
        row.className = 'activity-log-row';

        const timeElement = document.createElement('span');
        timeElement.className = 'log-timestamp';
        timeElement.textContent = entry.timestamp;

        const sourceBadge = document.createElement('span');
        sourceBadge.className = 'activity-source-badge';
        sourceBadge.textContent = entry.source;

        const messageElement = document.createElement('span');
        messageElement.className = 'log-message';
        messageElement.textContent = entry.message;

        row.append(timeElement, sourceBadge, messageElement);
        list.appendChild(row);
    }
}

export function renderSystemLogEntriesInto(
    list: HTMLElement | null,
    countLabel: HTMLElement | null,
    activeFilter: 'all' | SystemLogLevel,
) {
    const visibleEntries = activeFilter === 'all'
        ? systemLogEntries
        : systemLogEntries.filter(entry => entry.level === activeFilter);
    if (countLabel) {
        countLabel.textContent = `${visibleEntries.length} ${visibleEntries.length === 1 ? 'entry' : 'entries'}`;
    }
    if (!list) return;
    list.replaceChildren();
    if (visibleEntries.length === 0) {
        const empty = document.createElement('div');
        empty.className = 'activity-log-empty';
        const emptyText = document.createElement('p');
        emptyText.textContent = activeFilter === 'all'
            ? 'No system logs yet. Errors, warnings, and diagnostic messages will appear here.'
            : `No ${activeFilter} logs recorded.`;
        empty.appendChild(emptyText);
        list.appendChild(empty);
        return;
    }
    for (const entry of visibleEntries) {
        const row = document.createElement('div');
        row.className = `system-log-row log-level-${entry.level}`;

        const timeElement = document.createElement('span');
        timeElement.className = 'log-timestamp';
        timeElement.textContent = entry.timestamp;

        const levelBadge = document.createElement('span');
        levelBadge.className = `log-level-badge level-${entry.level}`;
        levelBadge.textContent = entry.level.toUpperCase();

        const messageElement = document.createElement('span');
        messageElement.className = 'log-message';
        messageElement.textContent = entry.message;

        row.append(timeElement, levelBadge, messageElement);
        list.appendChild(row);
    }
}
