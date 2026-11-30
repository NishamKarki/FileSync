// Author: Santosh Tripathee
// Settings page in the Windows Settings layout: back arrow and "Settings" header,
// group navigation on the left, and the selected group's rows on the right.

import {
    GetArchiveSettings,
    GetAutoSync,
    GetChunkSize,
    GetRegistrationStatus,
    GetWorkspaceFolders,
    OpenWorkspaceFolder,
    SaveArchiveSettings,
    SetAutoSync,
    SetChunkSize,
} from '../wailsjs/go/main/App';
import { Archive, ArrowLeft, Clock, Copy, Folder, Lock, Network, ScrollText, SlidersHorizontal, Terminal, createLucideIcon } from './icons';
import {
    type SystemLogLevel,
    clearActivityFeedEntries,
    clearSystemLogEntries,
    renderActivityEntriesInto,
    renderSystemLogEntriesInto,
    subscribeActivityFeed,
    subscribeSystemLogs,
} from './monitoring-store';

import './settings-page.css';

// Check whether this view has access to Go settings.
function hasGoBindings(): boolean {
    // Check for the native bridge before loading saved settings.
    return Boolean((window as { go?: unknown }).go);
}

// Archive auto-delete choices. The values match archiveAutoDeleteChoices in archive.go.
const autoDeleteChoices = [
    { value: 'off', label: 'Off' },
    { value: '15', label: '15 days' },
    { value: '30', label: '30 days' },
    { value: '45', label: '45 days' },
];

// The groups in the left list, in order. Each one draws its own page.
const settingsGroups = [
    { id: 'sync', title: 'Sync & Chunking', icon: SlidersHorizontal, render: renderSyncPage },
    { id: 'folders', title: 'Folders', icon: Folder, render: renderFoldersPage },
    { id: 'archive', title: 'Archive', icon: Archive, render: renderArchivePage },
    { id: 'device', title: 'Device & Network', icon: Network, render: renderDevicePage },
    { id: 'activity', title: 'Activity History', icon: ScrollText, render: renderActivityHistoryPage },
    { id: 'logs', title: 'System Logs', icon: Terminal, render: renderSystemLogsPage },
];

let settingsButton: HTMLButtonElement | null = null;
let settingsPage: HTMLDivElement | null = null;
let selectedGroupID = settingsGroups[0].id;
let savedTimer: number | undefined;
let cleanupActiveGroup: (() => void) | null = null;

// Called once by main-window.ts, after the main window is on the screen
export function setupSettingsPage() {
    settingsButton = document.querySelector<HTMLButtonElement>('#settings-button');
    settingsButton?.addEventListener('click', openSettingsPage);

    settingsPage = document.createElement('div');
    settingsPage.id = 'settings-page';
    settingsPage.className = 'settings-page';
    settingsPage.hidden = true;
    settingsPage.innerHTML = `
        <header class="settings-top">
            <button id="settings-back" class="settings-back" type="button" aria-label="Back to workspace"></button>
            <span>Settings</span>
        </header>
        <div class="settings-body">
            <nav id="settings-nav" class="settings-nav" aria-label="Settings groups"></nav>
            <main id="settings-content" class="settings-content"></main>
        </div>`;
    settingsPage.querySelector('#settings-back')?.appendChild(createLucideIcon(ArrowLeft, { size: 16 }));
    document.body.appendChild(settingsPage);

    document.getElementById('settings-back')?.addEventListener('click', closeSettingsPage);

    // Esc works like the back arrow
    document.addEventListener('keydown', (keyEvent) => {
        // Let Escape return the user to the workspace.
        if (keyEvent.key === 'Escape' && settingsPage && !settingsPage.hidden) closeSettingsPage();
    });
}

// Open Settings and restore the last selected group.
function openSettingsPage() {
    // Skip opening until the settings page has been mounted.
    if (!settingsPage) return;
    settingsPage.hidden = false;
    renderNav();
    void showGroup(selectedGroupID);
    document.getElementById('settings-back')?.focus();
}

// Close Settings and release its active subscriptions.
function closeSettingsPage() {
    // Stop the current group from receiving updates after Settings closes.
    cleanupActiveGroup?.();
    cleanupActiveGroup = null;
    if (settingsPage) settingsPage.hidden = true;
    settingsButton?.focus();
}

// Left list of groups, with the open one highlighted
function renderNav() {
    // Find the container for the settings tabs.
    const nav = document.getElementById('settings-nav');
    if (!nav) return;
    nav.replaceChildren();
    // Build the settings navigation from the available groups.
    for (const group of settingsGroups) {
        // Build one navigation button per settings group.
        const item = document.createElement('button');
        item.type = 'button';
        item.className = 'settings-nav-item';
        item.classList.toggle('selected', group.id === selectedGroupID);

        // Create the slot for the group icon.
        const iconWrap = document.createElement('span');
        iconWrap.className = 'settings-icon';
        iconWrap.appendChild(createLucideIcon(group.icon, { size: 16 }));

        // Add the group name next to its icon.
        const label = document.createElement('span');
        label.textContent = group.title;
        item.append(iconWrap, label);
        item.addEventListener('click', () => {
            selectedGroupID = group.id;
            renderNav();
            void showGroup(group.id);
        });
        nav.appendChild(item);
    }
}

// Select a group and render its settings.
async function showGroup(groupID: string) {
    cleanupActiveGroup?.();
    cleanupActiveGroup = null;
    // Find the shared content area for the selected group.
    const content = document.getElementById('settings-content');
    // Look up the selected group's title and renderer.
    const group = settingsGroups.find(settingsGroup => settingsGroup.id === groupID);
    // Skip rendering when the requested group or its container is missing.
    if (!content || !group) return;
    content.replaceChildren();
    // Create the heading for the selected settings group.
    const heading = document.createElement('h1');
    heading.textContent = group.title;
    content.appendChild(heading);
    await group.render(content);
}

// Show the current session's activity feed.
async function renderActivityHistoryPage(content: HTMLElement) {
    // Create the section that holds the history and its controls.
    const shell = document.createElement('section');
    shell.className = 'activity-log-section settings-log-shell';
    shell.innerHTML = `
        <div class="activity-log-controls">
            <span id="settings-activity-count" class="activity-log-count">0 events</span>
            <button id="settings-clear-activity" class="settings-open-button" type="button">Clear</button>
        </div>
        <div id="settings-activity-list" class="activity-log-list"></div>`;
    content.appendChild(shell);

    // Find the element that will display activity rows.
    const list = shell.querySelector<HTMLElement>('#settings-activity-list');
    // Find the label that shows the activity count.
    const countLabel = shell.querySelector<HTMLElement>('#settings-activity-count');
    shell.querySelector('#settings-clear-activity')?.addEventListener('click', clearActivityFeedEntries);

    // Redraw the history whenever its entries change.
    const render = () => renderActivityEntriesInto(list, countLabel);
    render();
    cleanupActiveGroup = subscribeActivityFeed(render);
}

// Show diagnostic entries with severity filters.
async function renderSystemLogsPage(content: HTMLElement) {
    let activeFilter: 'all' | SystemLogLevel = 'all';
    // Create the section that holds the log and its filters.
    const shell = document.createElement('section');
    shell.className = 'system-log-section settings-log-shell';
    shell.innerHTML = `
        <div class="activity-log-controls">
            <span id="settings-system-log-count" class="activity-log-count">0 entries</span>
            <div class="log-filter-group">
                <button class="log-filter-btn is-active" data-level="all" type="button">All</button>
                <button class="log-filter-btn" data-level="error" type="button">Errors</button>
                <button class="log-filter-btn" data-level="warn" type="button">Warnings</button>
                <button class="log-filter-btn" data-level="info" type="button">Info</button>
            </div>
            <button id="settings-clear-system-logs" class="settings-open-button" type="button">Clear</button>
        </div>
        <div id="settings-system-log-list" class="system-log-list"></div>`;
    content.appendChild(shell);

    // Find the element that will display diagnostic rows.
    const list = shell.querySelector<HTMLElement>('#settings-system-log-list');
    // Find the label that shows the filtered count.
    const countLabel = shell.querySelector<HTMLElement>('#settings-system-log-count');
    // Redraw using the severity selected when the callback runs.
    const render = () => renderSystemLogEntriesInto(list, countLabel, activeFilter);

    shell.querySelector('#settings-clear-system-logs')?.addEventListener('click', clearSystemLogEntries);
    shell.querySelectorAll<HTMLButtonElement>('.log-filter-btn').forEach(btn => {
        btn.addEventListener('click', () => {
            activeFilter = (btn.dataset.level ?? 'all') as 'all' | SystemLogLevel;
            shell.querySelectorAll<HTMLButtonElement>('.log-filter-btn').forEach(b => b.classList.toggle('is-active', b === btn));
            render();
        });
    });

    render();
    cleanupActiveGroup = subscribeSystemLogs(render);
}

// Offer the supported chunk sizes for new sync operations.
const chunkSizeChoices = [
    { value: 1024, label: '1 KiB' },
    { value: 4096, label: '4 KiB (Default)' },
    { value: 16384, label: '16 KiB' },
    { value: 65536, label: '64 KiB' },
    { value: 262144, label: '256 KiB' },
];

// Format folder sizes using units that fit the displayed value.
function formatFolderBytes(bytes: number): string {
    // Pick units based on the amount of data in the folder.
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(bytes < 10 * 1024 ? 1 : 0)} KB`;
    if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
    return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`;
}

// Show the saved chunk size and automatic sync preferences.
async function renderSyncPage(content: HTMLElement) {
    // Create the row that holds the chunk size selector.
    const chunkRow = document.createElement('div');
    chunkRow.className = 'settings-row';
    chunkRow.innerHTML = `
        <span class="settings-icon" data-slot="chunk"></span>
        <div class="settings-row-text">
            <label for="settings-chunk-size">Default fixed chunk size</label>
            <p>Block size used when splitting files for incremental sync</p>
        </div>
        <span id="settings-sync-saved" class="settings-saved" role="status"></span>
        <select id="settings-chunk-size">
            ${chunkSizeChoices.map(choice => `<option value="${choice.value}">${choice.label}</option>`).join('')}
        </select>`;
    chunkRow.querySelector('[data-slot="chunk"]')?.appendChild(createLucideIcon(SlidersHorizontal, { size: 16 }));

    // Create the row that holds the auto-sync switch.
    const autoSyncRow = document.createElement('div');
    autoSyncRow.className = 'settings-row';
    autoSyncRow.innerHTML = `
        <span class="settings-icon" data-slot="autosync"></span>
        <div class="settings-row-text">
            <label for="settings-auto-sync">Auto-sync on file change</label>
            <p>Automatically push modified files to online peers</p>
        </div>
        <input id="settings-auto-sync" type="checkbox">`;
    autoSyncRow.querySelector('[data-slot="autosync"]')?.appendChild(createLucideIcon(Clock, { size: 16 }));

    content.append(chunkRow, autoSyncRow);
    // Find the chunk size control created in the settings row.
    const chunkSelect = chunkRow.querySelector<HTMLSelectElement>('#settings-chunk-size');
    // Find the switch that enables automatic sync.
    const autoSyncCheckbox = autoSyncRow.querySelector<HTMLInputElement>('#settings-auto-sync');
    // Find the note that displays the result of saving a change.
    const note = chunkRow.querySelector<HTMLElement>('#settings-sync-saved');

    // Show whether the sync preference was saved.
    const notifySyncSaved = (message: string, isError: boolean) => {
        if (!note) return;
        note.textContent = message;
        note.classList.toggle('settings-saved-error', isError);
        window.clearTimeout(savedTimer);
        // Clear successful save feedback after two seconds.
        if (!isError) savedTimer = window.setTimeout(() => { note.textContent = ''; }, 2000);
    };

    if (!hasGoBindings()) {
        if (chunkSelect) chunkSelect.value = '4096';
        return;
    }

    try {
        // Load both sync preferences together before updating the controls.
        const [chunkSize, autoSync] = await Promise.all([GetChunkSize(), GetAutoSync()]);
        // Populate the controls with the settings reported by Go.
        if (chunkSelect) chunkSelect.value = String(chunkSize);
        if (autoSyncCheckbox) autoSyncCheckbox.checked = autoSync;
    } catch (loadError) {
        notifySyncSaved(`Cannot load: ${loadError}`, true);
    }

    chunkSelect?.addEventListener('change', async () => {
        try {
            await SetChunkSize(Number(chunkSelect.value));
            window.dispatchEvent(new CustomEvent('filesync:settings-updated'));
            notifySyncSaved('Saved', false);
        } catch (saveError) {
            notifySyncSaved(`Error: ${saveError}`, true);
        }
    });

    autoSyncCheckbox?.addEventListener('change', async () => {
        try {
            await SetAutoSync(autoSyncCheckbox.checked, 'all');
            window.dispatchEvent(new CustomEvent('filesync:settings-updated'));
            notifySyncSaved('Saved', false);
        } catch (saveError) {
            notifySyncSaved(`Error: ${saveError}`, true);
        }
    });
}

// Show the active device and its coordinator status.
async function renderDevicePage(content: HTMLElement) {
    if (!hasGoBindings()) {
        // Show what is unavailable in a browser-only preview.
        const emptyRow = document.createElement('div');
        emptyRow.className = 'settings-row settings-row-info';
        emptyRow.textContent = 'Device details are available when running the desktop app.';
        content.appendChild(emptyRow);
        return;
    }

    try {
        // Read current device registration from Go.
        const status = await GetRegistrationStatus();
        // Build the fields used in the device summary.
        const rows: { label: string; value: string; copyable?: boolean }[] = [
            { label: 'Device Name', value: status.deviceName || 'Not set', copyable: true },
            { label: 'Device ID', value: status.deviceId || 'Not registered', copyable: Boolean(status.deviceId) },
            { label: 'Role', value: status.coordinator ? 'Coordinator' : 'Client' },
            { label: 'Local Address', value: status.localAddress || 'Unavailable', copyable: Boolean(status.localAddress) },
            { label: 'Coordinator Address', value: status.coordinatorAddress || 'None', copyable: Boolean(status.coordinatorAddress) },
            { label: 'Registration State', value: status.registered ? `Connected (${status.state || 'registered'})` : (status.state || 'Not connected') },
        ];

        // Render each device setting next to its label.
        for (const item of rows) {
            // Create a row for one device field.
            const row = document.createElement('div');
            row.className = 'settings-row';

            // Group the field name and its value.
            const textWrap = document.createElement('div');
            textWrap.className = 'settings-row-text';
            // Create the label for this field.
            const title = document.createElement('p');
            title.className = 'settings-row-title';
            title.textContent = item.label;
            // Show the device value next to its label.
            const valueText = document.createElement('p');
            valueText.className = 'settings-folder-path';
            valueText.textContent = item.value;
            textWrap.append(title, valueText);
            row.appendChild(textWrap);

            if (item.copyable) {
                // Offer a copy action for values such as the device ID.
                const copyButton = document.createElement('button');
                copyButton.type = 'button';
                copyButton.className = 'settings-open-button settings-copy-button';
                copyButton.append(createLucideIcon(Copy, { size: 13 }), document.createTextNode('Copy'));
                copyButton.addEventListener('click', async () => {
                    try {
                        await navigator.clipboard.writeText(item.value);
                        // Find the copy label to show temporary confirmation.
                        const labelNode = copyButton.lastChild;
                        // Give immediate feedback after copying a device value.
                        if (labelNode) labelNode.textContent = 'Copied';
                        window.setTimeout(() => {
                            if (labelNode) labelNode.textContent = 'Copy';
                        }, 1500);
                    } catch {
                        // Clipboard unavailable in restricted contexts
                    }
                });
                row.appendChild(copyButton);
            }
            content.appendChild(row);
        }
    } catch (loadError) {
        // Show a message when the current device information cannot be loaded.
        const errorRow = document.createElement('div');
        errorRow.className = 'settings-row settings-row-info';
        errorRow.textContent = `Cannot load device details: ${loadError}`;
        content.appendChild(errorRow);
    }
}

// Show the folders this installation uses.
async function renderFoldersPage(content: HTMLElement) {
    if (!hasGoBindings()) {
        // Explain why folder information is unavailable in a browser preview.
        const emptyRow = document.createElement('div');
        emptyRow.className = 'settings-row settings-row-info';
        emptyRow.textContent = 'Folder paths are available when running the desktop app.';
        content.appendChild(emptyRow);
        return;
    }

    // Reserve a place for folder loading and action feedback.
    const statusBanner = document.createElement('p');
    statusBanner.className = 'settings-folder-status';
    statusBanner.hidden = true;
    content.appendChild(statusBanner);

    try {
        // Read the local paths and sizes from Go.
        const folders = await GetWorkspaceFolders();
        // Show each app folder with its path and size.
        for (const folder of folders) {
            // Create one settings row for each folder.
            const row = document.createElement('div');
            row.className = 'settings-row';

            // Create the slot for the folder icon.
            const iconWrap = document.createElement('span');
            iconWrap.className = 'settings-icon';
            iconWrap.appendChild(createLucideIcon(Folder, { size: 16 }));

            // Group the human-readable folder name and path.
            const textWrap = document.createElement('div');
            textWrap.className = 'settings-row-text';
            // Show what the folder is used for.
            const title = document.createElement('p');
            title.className = 'settings-row-title';
            title.textContent = folder.label;
            // Show the exact path on this device.
            const pathText = document.createElement('p');
            pathText.className = 'settings-folder-path';
            pathText.textContent = folder.path;
            pathText.title = folder.path;
            textWrap.append(title, pathText);

            // Add the formatted folder size to the row.
            const sizeBadge = document.createElement('span');
            sizeBadge.className = 'settings-folder-size';
            sizeBadge.textContent = formatFolderBytes(folder.sizeBytes ?? 0);

            // Let the user open this folder in the operating system.
            const openButton = document.createElement('button');
            openButton.type = 'button';
            openButton.className = 'settings-open-button';
            openButton.textContent = 'Open Folder';
            openButton.addEventListener('click', async () => {
                statusBanner.hidden = true;
                openButton.disabled = true;
                try {
                    await OpenWorkspaceFolder(folder.key);
                } catch (openError) {
                    statusBanner.textContent = `Could not open ${folder.label}: ${openError}`;
                    statusBanner.hidden = false;
                } finally {
                    openButton.disabled = false;
                }
            });

            row.append(iconWrap, textWrap, sizeBadge, openButton);
            content.appendChild(row);
        }
    } catch (loadError) {
        statusBanner.textContent = `Cannot load folder paths: ${loadError}`;
        statusBanner.hidden = false;
    }
}

// Archive page: one setting row, saved as soon as it changes
async function renderArchivePage(content: HTMLElement) {
    // Create the row that controls automatic archive deletion.
    const autoDeleteRow = document.createElement('div');
    autoDeleteRow.className = 'settings-row';
    autoDeleteRow.innerHTML = `
        <span class="settings-icon" data-slot="clock"></span>
        <div class="settings-row-text">
            <label for="archive-auto-delete">Delete archived files automatically</label>
            <p>Removes files from the archive after the chosen time</p>
        </div>
        <span id="archive-saved" class="settings-saved" role="status"></span>
        <select id="archive-auto-delete">
            ${autoDeleteChoices.map(choice => `<option value="${choice.value}">${choice.label}</option>`).join('')}
        </select>`;
    autoDeleteRow.querySelector('[data-slot="clock"]')?.appendChild(createLucideIcon(Clock, { size: 16 }));

    // Show the retention lock as a separate setting.
    const lockRow = document.createElement('div');
    lockRow.className = 'settings-row settings-row-info';
    lockRow.innerHTML = `
        <span class="settings-icon" data-slot="lock"></span>
        <div class="settings-row-text">
            <p class="settings-row-title">Archived files stay locked for at least 15 days</p>
            <p>A shorter period only applies to newly archived files</p>
        </div>`;
    lockRow.querySelector('[data-slot="lock"]')?.appendChild(createLucideIcon(Lock, { size: 16 }));

    content.append(autoDeleteRow, lockRow);

    // Find the archive retention selector after creating the row.
    const dropdown = autoDeleteRow.querySelector<HTMLSelectElement>('#archive-auto-delete');
    if (!hasGoBindings()) {
        if (dropdown) dropdown.value = 'off';
        return;
    }

    try {
        // Read the saved retention preference and lock length.
        const settings = await GetArchiveSettings();
        if (dropdown) dropdown.value = settings.autoDeleteDays;
    } catch (loadError) {
        showSaved(`Cannot load: ${loadError}`, true);
    }
    dropdown?.addEventListener('change', () => { void saveAutoDelete(dropdown.value); });
}

// Persist the archive retention choice.
async function saveAutoDelete(autoDeleteDays: string) {
    // Skip saving when the archive settings binding is unavailable.
    if (!hasGoBindings()) return;
    try {
        await SaveArchiveSettings(autoDeleteDays);
        showSaved('Saved', false);
    } catch (saveError) {
        showSaved(`Couldn't save: ${saveError}`, true);
    }
}

// Small "Saved" note next to the dropdown that disappears after 2 seconds
function showSaved(message: string, isError: boolean) {
    // Find the archive note used for save feedback.
    const note = document.getElementById('archive-saved');
    if (!note) return;
    note.textContent = message;
    note.classList.toggle('settings-saved-error', isError);
    window.clearTimeout(savedTimer);
    if (!isError) savedTimer = window.setTimeout(() => { note.textContent = ''; }, 2000);
}
