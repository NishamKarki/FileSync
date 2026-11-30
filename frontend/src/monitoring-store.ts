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

// Cap each feed so a long session uses a bounded amount of memory.
const MAX_MONITORING_ENTRIES = 200;
// Keep recent user-facing activity in memory.
const activityFeedEntries: ActivityFeedEntry[] = [];
// Keep diagnostic messages available for this session.
const systemLogEntries: SystemLogEntry[] = [];
// Track the views that redraw when activity changes.
const activityListeners = new Set<() => void>();
// Track the views that redraw when diagnostic logs change.
const systemLogListeners = new Set<() => void>();

// Format a timestamp for an activity or log entry.
function formatLogTimestamp(): string {
    // Format the event time in the viewing device's locale.
    return new Date().toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
}

// Refresh each view watching the activity feed.
function notifyActivityListeners() {
    // Tell each open activity view to redraw.
    for (const listener of activityListeners) listener();
}

// Refresh each view watching system logs.
function notifySystemLogListeners() {
    // Tell each log subscriber that new data is available.
    for (const listener of systemLogListeners) listener();
}

// Record one activity update and refresh the waiting views.
export function appendActivityFeedEntry(source: string, message: string) {
    // Remove extra whitespace before checking whether the message is useful.
    const trimmed = message.trim();
    if (!trimmed || trimmed === 'No recent activity') return;
    // Compare with the newest entry to avoid consecutive duplicates.
    const latest = activityFeedEntries[0];
    // Skip repeated status messages from the same source.
    if (latest && latest.source === source && latest.message === trimmed) return;
    activityFeedEntries.unshift({
        timestamp: formatLogTimestamp(),
        source,
        message: trimmed,
    });
    // Trim old activity entries to keep the session history bounded.
    if (activityFeedEntries.length > MAX_MONITORING_ENTRIES) {
        activityFeedEntries.length = MAX_MONITORING_ENTRIES;
    }
    notifyActivityListeners();
}

// Remove all entries from the activity history.
export function clearActivityFeedEntries() {
    // Empty the feed before asking its views to redraw.
    activityFeedEntries.length = 0;
    notifyActivityListeners();
}

// Register a view for activity updates and return its cleanup callback.
export function subscribeActivityFeed(listener: () => void): () => void {
    activityListeners.add(listener);
    // Return a cleanup callback for views that stop observing activity.
    return () => {
        activityListeners.delete(listener);
    };
}

// Record a diagnostic message with its severity.
export function appendSystemLog(level: SystemLogLevel, message: string) {
    // Remove extra whitespace before checking for an empty log.
    const trimmed = message.trim();
    if (!trimmed) return;
    // Compare with the newest log to avoid repeating the same severity and message.
    const latest = systemLogEntries[0];
    // Skip a log message when it repeats the latest entry.
    if (latest && latest.level === level && latest.message === trimmed) return;
    systemLogEntries.unshift({
        timestamp: formatLogTimestamp(),
        level,
        message: trimmed,
    });
    // Keep long-running sessions from accumulating unlimited logs.
    if (systemLogEntries.length > MAX_MONITORING_ENTRIES) {
        systemLogEntries.length = MAX_MONITORING_ENTRIES;
    }
    notifySystemLogListeners();
}

// Remove all entries from the system log.
export function clearSystemLogEntries() {
    // Empty the diagnostics before asking the log views to redraw.
    systemLogEntries.length = 0;
    notifySystemLogListeners();
}

// Register a view for log updates and return its cleanup callback.
export function subscribeSystemLogs(listener: () => void): () => void {
    systemLogListeners.add(listener);
    // Return a cleanup callback for the log listener.
    return () => {
        systemLogListeners.delete(listener);
    };
}

// Display the current activity history and event count.
export function renderActivityEntriesInto(list: HTMLElement | null, countLabel: HTMLElement | null) {
    if (countLabel) {
        countLabel.textContent = `${activityFeedEntries.length} ${activityFeedEntries.length === 1 ? 'event' : 'events'}`;
    }
    if (!list) return;
    list.replaceChildren();
    if (activityFeedEntries.length === 0) {
        // Create a placeholder when the session has no activity yet.
        const empty = document.createElement('div');
        empty.className = 'activity-log-empty';
        // Explain what will appear here once activity starts.
        const emptyText = document.createElement('p');
        emptyText.textContent = 'No activity yet. File changes, sync transfers, and conflict detections will appear here in real time.';
        empty.appendChild(emptyText);
        list.appendChild(empty);
        return;
    }
    // Render session activity in the order kept by the store.
    for (const entry of activityFeedEntries) {
        // Create one row for the activity entry.
        const row = document.createElement('div');
        row.className = 'activity-log-row';

        // Create the label that shows when the activity happened.
        const timeElement = document.createElement('span');
        timeElement.className = 'log-timestamp';
        timeElement.textContent = entry.timestamp;

        // Create a badge to identify where the activity came from.
        const sourceBadge = document.createElement('span');
        sourceBadge.className = 'activity-source-badge';
        sourceBadge.textContent = entry.source;

        // Create the text that describes what happened.
        const messageElement = document.createElement('span');
        messageElement.className = 'log-message';
        messageElement.textContent = entry.message;

        row.append(timeElement, sourceBadge, messageElement);
        list.appendChild(row);
    }
}

// Display system logs that match the current severity filter.
export function renderSystemLogEntriesInto(
    list: HTMLElement | null,
    countLabel: HTMLElement | null,
    activeFilter: 'all' | SystemLogLevel,
) {
    // Use the full log for All or select entries with the chosen severity.
    const visibleEntries = activeFilter === 'all'
        ? systemLogEntries
        : systemLogEntries.filter(entry => entry.level === activeFilter);
    if (countLabel) {
        countLabel.textContent = `${visibleEntries.length} ${visibleEntries.length === 1 ? 'entry' : 'entries'}`;
    }
    if (!list) return;
    list.replaceChildren();
    if (visibleEntries.length === 0) {
        // Create a placeholder when no logs match this view.
        const empty = document.createElement('div');
        empty.className = 'activity-log-empty';
        // Explain why the log list is empty.
        const emptyText = document.createElement('p');
        emptyText.textContent = activeFilter === 'all'
            ? 'No system logs yet. Errors, warnings, and diagnostic messages will appear here.'
            : `No ${activeFilter} logs recorded.`;
        empty.appendChild(emptyText);
        list.appendChild(empty);
        return;
    }
    // Render only logs that match the selected severity.
    for (const entry of visibleEntries) {
        // Create one row for the diagnostic entry.
        const row = document.createElement('div');
        row.className = `system-log-row log-level-${entry.level}`;

        // Show when the diagnostic message was recorded.
        const timeElement = document.createElement('span');
        timeElement.className = 'log-timestamp';
        timeElement.textContent = entry.timestamp;

        // Mark the log entry with its severity.
        const levelBadge = document.createElement('span');
        levelBadge.className = `log-level-badge level-${entry.level}`;
        levelBadge.textContent = entry.level.toUpperCase();

        // Show the diagnostic message as plain text.
        const messageElement = document.createElement('span');
        messageElement.className = 'log-message';
        messageElement.textContent = entry.message;

        row.append(timeElement, levelBadge, messageElement);
        list.appendChild(row);
    }
}
