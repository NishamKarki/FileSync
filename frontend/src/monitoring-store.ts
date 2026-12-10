// Shared in-memory store for live activity feed and diagnostic system logs.
// Keeps recent monitoring data available to different frontend components
// without requiring each view to maintain its own separate copy.

export type SystemLogLevel = 'info' | 'warn' | 'error';


/*
 * Represents one item shown in the live FileSync activity feed.
 */
export interface ActivityFeedEntry {
    timestamp: string;
    source: string;
    message: string;
}


/*
 * Represents one diagnostic system-log entry and its severity level.
 */
export interface SystemLogEntry {
    timestamp: string;
    level: SystemLogLevel;
    message: string;
}


/*
 * Limit both monitoring buffers so a long-running FileSync session does not
 * keep accumulating frontend log entries indefinitely.
 */
const MAX_MONITORING_ENTRIES = 200;

const activityBuffer: ActivityFeedEntry[] = [];
const logBuffer: SystemLogEntry[] = [];


// Subscribers are notified whenever their corresponding buffer changes.
const activitySubscribers = new Set<() => void>();
const logSubscribers = new Set<() => void>();


/*
 * Return the current local time in the compact format displayed beside
 * activity and system-log entries.
 */
function currentClockLabel(): string {
    return new Date().toLocaleTimeString(
        [],
        {
            hour: '2-digit',
            minute: '2-digit',
            second: '2-digit',
        },
    );
}


/*
 * Notify every component currently subscribed to activity-feed updates.
 */
function broadcastActivity() {
    for (const cb of activitySubscribers) {
        cb();
    }
}


/*
 * Notify every component currently subscribed to diagnostic-log updates.
 */
function broadcastLogs() {
    for (const cb of logSubscribers) {
        cb();
    }
}


/*
 * Add a new live activity event to the beginning of the activity buffer.
 * Empty placeholder messages and immediate duplicate entries are ignored.
 */
export function appendActivityFeedEntry(
    source: string,
    message: string,
) {
    const cleanMsg = message.trim();

    // Do not store empty messages or the UI's default placeholder text.
    if (!cleanMsg || cleanMsg === 'No recent activity') return;

    const head = activityBuffer[0];

    // Avoid repeating the exact same event twice in a row.
    if (
        head &&
        head.source === source &&
        head.message === cleanMsg
    ) {
        return;
    }


    // Newest activity appears first in the feed.
    activityBuffer.unshift({
        timestamp: currentClockLabel(),
        source,
        message: cleanMsg,
    });


    // Keep only the most recent monitoring entries.
    if (activityBuffer.length > MAX_MONITORING_ENTRIES) {
        activityBuffer.length = MAX_MONITORING_ENTRIES;
    }

    broadcastActivity();
}


/*
 * Remove all current activity-feed entries and notify active views.
 */
export function clearActivityFeedEntries() {
    activityBuffer.length = 0;
    broadcastActivity();
}


/*
 * Register a callback that runs whenever the activity feed changes.
 * The returned function removes the listener when a component no longer
 * needs updates.
 */
export function subscribeActivityFeed(
    listener: () => void,
): () => void {
    activitySubscribers.add(listener);

    return () => {
        activitySubscribers.delete(listener);
    };
}


/*
 * Add a diagnostic log message to the system-log buffer.
 * Consecutive duplicate messages with the same severity are ignored.
 */
export function appendSystemLog(
    level: SystemLogLevel,
    message: string,
) {
    const cleanMsg = message.trim();

    if (!cleanMsg) return;

    const head = logBuffer[0];

    // Prevent identical repeated messages from flooding the visible log.
    if (
        head &&
        head.level === level &&
        head.message === cleanMsg
    ) {
        return;
    }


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


/*
 * Remove all diagnostic system-log entries and notify subscribers.
 */
export function clearSystemLogEntries() {
    logBuffer.length = 0;
    broadcastLogs();
}


/*
 * Register a callback for system-log changes and return an unsubscribe
 * function for removing that callback later.
 */
export function subscribeSystemLogs(
    listener: () => void,
): () => void {
    logSubscribers.add(listener);

    return () => {
        logSubscribers.delete(listener);
    };
}


/*
 * Build the placeholder displayed when an activity or log view currently has
 * no entries to show.
 */
function buildEmptyPlaceholder(
    text: string,
): HTMLDivElement {
    const box = document.createElement('div');
    box.className = 'activity-log-empty';

    const label = document.createElement('p');
    label.textContent = text;

    box.appendChild(label);

    return box;
}


/*
 * Create one styled span used inside activity-feed and system-log rows.
 */
function buildLogSpan(
    className: string,
    text: string,
): HTMLSpanElement {
    const el = document.createElement('span');
    el.className = className;
    el.textContent = text;

    return el;
}


/*
 * Render the current activity buffer into the supplied container and update
 * the event counter shown by the monitoring interface.
 */
export function renderActivityEntriesInto(
    container: HTMLElement | null,
    counter: HTMLElement | null,
) {

    // Keep the visible counter synchronized with the current buffer size.
    if (counter) {
        const unit =
            activityBuffer.length === 1
                ? 'event'
                : 'events';

        counter.textContent =
            `${activityBuffer.length} ${unit}`;
    }


    if (!container) return;

    // Rebuild the view from the current in-memory activity state.
    container.replaceChildren();


    if (activityBuffer.length === 0) {
        container.appendChild(
            buildEmptyPlaceholder(
                'No activity yet. File changes, sync transfers, and conflict detections will appear here in real time.',
            ),
        );

        return;
    }


    /*
     * Activity entries are already stored newest-first, so rendering the
     * buffer directly keeps the latest FileSync events at the top.
     */
    for (const item of activityBuffer) {
        const row = document.createElement('div');
        row.className = 'activity-log-row';

        row.append(
            buildLogSpan(
                'log-timestamp',
                item.timestamp,
            ),
            buildLogSpan(
                'activity-source-badge',
                item.source,
            ),
            buildLogSpan(
                'log-message',
                item.message,
            ),
        );

        container.appendChild(row);
    }
}


/*
 * Render diagnostic system logs into the supplied container.
 * The caller may display every entry or restrict the view to a selected
 * info, warning, or error severity.
 */
export function renderSystemLogEntriesInto(
    container: HTMLElement | null,
    counter: HTMLElement | null,
    activeFilter: 'all' | SystemLogLevel,
) {

    // Apply the selected severity filter without modifying the stored buffer.
    const filtered =
        activeFilter === 'all'
            ? logBuffer
            : logBuffer.filter(
                item => item.level === activeFilter,
            );


    if (counter) {
        const unit =
            filtered.length === 1
                ? 'entry'
                : 'entries';

        counter.textContent =
            `${filtered.length} ${unit}`;
    }


    if (!container) return;

    container.replaceChildren();


    /*
     * Use a different empty-state message depending on whether the entire log
     * is empty or only the selected severity has no matching entries.
     */
    if (filtered.length === 0) {
        const emptyMsg =
            activeFilter === 'all'
                ? 'No system logs yet. Errors, warnings, and diagnostic messages will appear here.'
                : `No ${activeFilter} logs recorded.`;

        container.appendChild(
            buildEmptyPlaceholder(emptyMsg),
        );

        return;
    }


    /*
     * Each row receives a level-specific CSS class and badge so info,
     * warning, and error entries can be visually distinguished.
     */
    for (const item of filtered) {
        const row = document.createElement('div');

        row.className =
            `system-log-row log-level-${item.level}`;

        row.append(
            buildLogSpan(
                'log-timestamp',
                item.timestamp,
            ),
            buildLogSpan(
                `log-level-badge level-${item.level}`,
                item.level.toUpperCase(),
            ),
            buildLogSpan(
                'log-message',
                item.message,
            ),
        );

        container.appendChild(row);
    }
}