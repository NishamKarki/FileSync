// The workspace and Settings views share their in-memory diagnostic history.
// Each view subscribes to buffer changes and renders its own visible slice.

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
const monitoringEntryLimit = 200;

const monitoringActivityBuffer: ActivityFeedEntry[] = [];
const monitoringLogBuffer: SystemLogEntry[] = [];


// Subscribers are notified whenever their corresponding buffer changes.
const activityFeedListeners = new Set<() => void>();
const systemLogListeners = new Set<() => void>();

/** Put a row at the front of its session history and drop any expired rows.
 * The caller handles duplicate detection and notifies its own listeners. */
function prependMonitoringEntry<StoredMonitoringEntry>(
    targetMonitoringBuffer: StoredMonitoringEntry[],
    newMonitoringEntry: StoredMonitoringEntry,
): void {
    targetMonitoringBuffer.unshift(newMonitoringEntry);
    if (targetMonitoringBuffer.length > monitoringEntryLimit) {
        targetMonitoringBuffer.length = monitoringEntryLimit;
    }
}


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
function notifyActivityListeners() {
    for (const onActivityChanged of activityFeedListeners) {
        onActivityChanged();
    }
}


/*
 * Notify every component currently subscribed to diagnostic-log updates.
 */
function notifyLogListeners() {
    for (const onLogChanged of systemLogListeners) {
        onLogChanged();
    }
}


/*
 * Add a new live activity event to the beginning of the activity buffer.
 * Empty placeholder messages and immediate duplicate entries are ignored.
 */
export function appendActivityFeedEntry(
    currentEventSource: string,
    currentStatusMessage: string,
) {
    const normalizedActivityMessage = currentStatusMessage.trim();

    // The empty-state label belongs to the view and never enters the history.
    if (!normalizedActivityMessage || normalizedActivityMessage === 'No recent activity') return;

    const latestActivityEntry = monitoringActivityBuffer[0];

    // Avoid repeating the exact same event twice in a row.
    if (
        latestActivityEntry &&
        latestActivityEntry.source === currentEventSource &&
        latestActivityEntry.message === normalizedActivityMessage
    ) {
        return;
    }


    // Capture the display time once so both views use the same timestamp.
    prependMonitoringEntry(monitoringActivityBuffer, {
        timestamp: currentClockLabel(),
        source: currentEventSource,
        // Keep the user-visible message with its corresponding state.
        message: normalizedActivityMessage,
    });



    notifyActivityListeners();
}


/*
 * Remove all current activity-feed entries and notify active views.
 */
export function clearActivityFeedEntries() {
    monitoringActivityBuffer.length = 0;
    notifyActivityListeners();
}


/*
 * Register a callback that runs whenever the activity feed changes.
 * The returned function removes the listener when a component no longer
 * needs updates.
 */
export function subscribeActivityFeed(
    registeredEventListener: () => void,
): () => void {
    activityFeedListeners.add(registeredEventListener);

    return () => {
        activityFeedListeners.delete(registeredEventListener);
    };
}


/*
 * Add a diagnostic log message to the system-log buffer.
 * Consecutive duplicate messages with the same severity are ignored.
 */
export function appendSystemLog(
    currentLogLevel: SystemLogLevel,
    currentStatusMessage: string,
) {
    const normalizedLogMessage = currentStatusMessage.trim();

    // Exit early when the normalized log message is unavailable.
    if (!normalizedLogMessage) return;

    const latestSystemLogEntry = monitoringLogBuffer[0];

    // Only adjacent duplicates are dropped. A later recurrence still appears.
    if (
        latestSystemLogEntry &&
        latestSystemLogEntry.level === currentLogLevel &&
        latestSystemLogEntry.message === normalizedLogMessage
    ) {
        return;
    }


    prependMonitoringEntry(monitoringLogBuffer, {
        timestamp: currentClockLabel(),
        level: currentLogLevel,
        // Keep the user-visible message with its corresponding state.
        message: normalizedLogMessage,
    });



    notifyLogListeners();
}


/*
 * Remove all diagnostic system-log entries and notify subscribers.
 */
export function clearSystemLogEntries() {
    monitoringLogBuffer.length = 0;
    notifyLogListeners();
}


/*
 * Register a callback for system-log changes and return an unsubscribe
 * function for removing that callback later.
 */
export function subscribeSystemLogs(
    registeredEventListener: () => void,
): () => void {
    systemLogListeners.add(registeredEventListener);

    return () => {
        systemLogListeners.delete(registeredEventListener);
    };
}


/*
 * Build the placeholder displayed when an activity or log view currently has
 * no entries to show.
 */
function buildEmptyPlaceholder(
    currentDisplayText: string,
): HTMLDivElement {
    // Build the monitoring empty state before inserting it into the page.
    const monitoringEmptyState = document.createElement('div');
    monitoringEmptyState.className = 'activity-log-empty';

    const visibleDisplayLabel = document.createElement('p');
    // Display the new display label text without interpreting it as markup.
    visibleDisplayLabel.textContent = currentDisplayText;

    monitoringEmptyState.appendChild(visibleDisplayLabel);

    return monitoringEmptyState;
}


/*
 * Create one styled span used inside activity-feed and system-log rows.
 */
function buildLogSpan(
    monitoringClassName: string,
    currentDisplayText: string,
): HTMLSpanElement {
    // Build the styled log span before inserting it into the page.
    const styledLogSpan = document.createElement('span');
    styledLogSpan.className = monitoringClassName;
    styledLogSpan.textContent = currentDisplayText;

    return styledLogSpan;
}


/*
 * Render the current activity buffer into the supplied container and update
 * the event counter shown by the monitoring interface.
 */
export function renderActivityEntriesInto(
    currentViewContainer: HTMLElement | null,
    visibleEntryCountElement: HTMLElement | null,
) {

    // Keep the visible counter synchronized with the current buffer size.
    if (visibleEntryCountElement) {
        const entriesIntoUnit =
            monitoringActivityBuffer.length === 1
                ? 'event'
                : 'events';

        // Display the new entry count text without interpreting it as markup.
        visibleEntryCountElement.textContent =
            `${monitoringActivityBuffer.length} ${entriesIntoUnit}`;
    }


    if (!currentViewContainer) return;

    // Rebuild the view from the current in-memory activity state.
    currentViewContainer.replaceChildren();


    if (monitoringActivityBuffer.length === 0) {
        currentViewContainer.appendChild(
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
    for (const currentListItem of monitoringActivityBuffer) {
        const currentDataRow = document.createElement('div');
        currentDataRow.className = 'activity-log-row';

        currentDataRow.append(
            buildLogSpan(
                'log-timestamp',
                currentListItem.timestamp,
            ),
            buildLogSpan(
                'activity-source-badge',
                currentListItem.source,
            ),
            buildLogSpan(
                'log-message',
                currentListItem.message,
            ),
        );

        // Place the data row inside the view.
        currentViewContainer.appendChild(currentDataRow);
    }
}


/*
 * Render diagnostic system logs into the supplied container.
 * The caller may display every entry or restrict the view to a selected
 * info, warning, or error severity.
 */
export function renderSystemLogEntriesInto(
    currentViewContainer: HTMLElement | null,
    visibleEntryCountElement: HTMLElement | null,
    monitoringActiveFilter: 'all' | SystemLogLevel,
) {

    // Apply the selected severity filter without modifying the stored buffer.
    const entriesIntoFiltered =
        monitoringActiveFilter === 'all'
            ? monitoringLogBuffer
            : monitoringLogBuffer.filter(
                currentListItem => currentListItem.level === monitoringActiveFilter,
            );


    if (visibleEntryCountElement) {
        const entriesIntoUnit =
            entriesIntoFiltered.length === 1
                ? 'entry'
                : 'entries';

        // Display the new entry count text without interpreting it as markup.
        visibleEntryCountElement.textContent =
            `${entriesIntoFiltered.length} ${entriesIntoUnit}`;
    }


    if (!currentViewContainer) return;

    currentViewContainer.replaceChildren();


    /*
     * Use a different empty-state message depending on whether the entire log
     * is empty or only the selected severity has no matching entries.
     */
    if (entriesIntoFiltered.length === 0) {
        const monitoringEmptyMsg =
            monitoringActiveFilter === 'all'
                ? 'No system logs yet. Errors, warnings, and diagnostic messages will appear here.'
                : `No ${monitoringActiveFilter} logs recorded.`;

        currentViewContainer.appendChild(
            buildEmptyPlaceholder(monitoringEmptyMsg),
        );

        return;
    }


    /*
     * Each row receives a level-specific CSS class and badge so info,
     * warning, and error entries can be visually distinguished.
     */
    for (const entriesIntoItem of entriesIntoFiltered) {
        const currentDataRow = document.createElement('div');

        currentDataRow.className =
            `system-log-row log-level-${entriesIntoItem.level}`;

        currentDataRow.append(
            buildLogSpan(
                'log-timestamp',
                entriesIntoItem.timestamp,
            ),
            buildLogSpan(
                `log-level-badge level-${entriesIntoItem.level}`,
                entriesIntoItem.level.toUpperCase(),
            ),
            buildLogSpan(
                'log-message',
                entriesIntoItem.message,
            ),
        );

        // Place the data row inside the view.
        currentViewContainer.appendChild(currentDataRow);
    }
}
