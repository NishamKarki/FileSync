// Author: Santosh Tripathee
// The settings view places a back button next to the title,
// with categories on the left and the active category's controls on the right.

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

// Detect whether the Wails settings API is available in this view.
function hasGoBindings(): boolean {
    // Validate for the native bridge before loading saved settings.
    return Boolean((window as { go?: unknown }).go);
}

// Use the retention values recognized by archiveAutoDeleteChoices in archive.go.
const autoDeleteChoices = [
    { value: 'off', label: 'Off' },
    { value: '15', label: '15 days' },
    { value: '30', label: '30 days' },
    { value: '45', label: '45 days' },
];

// The groups in the navigation list, in order. Each one draws its own page.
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

// Invoked once by main-window.ts, after the workspace window is on the screen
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

    // Escape triggers the same navigation as the back arrow.
    document.addEventListener('keydown', (keyEvent) => {
        // Bind Escape to the same return action as the back button.
        if (keyEvent.key === 'Escape' && settingsPage && !settingsPage.hidden) closeSettingsPage();
    });
}

// Show Settings with the previously selected group active.
function openSettingsPage() {
    // Bypass opening until the settings page has been mounted.
    if (!settingsPage) return;
    settingsPage.hidden = false;
    renderNav();
    void showGroup(selectedGroupID);
    document.getElementById('settings-back')?.focus();
}

// Dismiss the settings view and unsubscribe from the active group.
function closeSettingsPage() {
    // End the active group from receiving updates after Settings closes.
    cleanupActiveGroup?.();
    cleanupActiveGroup = null;
    if (settingsPage) settingsPage.hidden = true;
    settingsButton?.focus();
}

// Navigation list of groups, with the open one highlighted
function renderNav() {
    // Locate the container for the settings tabs.
    const nav = document.getElementById('settings-nav');
    if (!nav) return;
    nav.replaceChildren();
    // Assemble the settings navigation from the available groups.
    for (const group of settingsGroups) {
        // Assemble one navigation button per settings group.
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

// Choose a group and render its settings.
async function showGroup(groupID: string) {
    cleanupActiveGroup?.();
    cleanupActiveGroup = null;
    // Locate the shared content area for the selected group.
    const content = document.getElementById('settings-content');
    // Resolve the active category to its heading and render function.
    const group = settingsGroups.find(settingsGroup => settingsGroup.id === groupID);
    // Bypass rendering when the requested group or its container is missing.
    if (!content || !group) return;
    content.replaceChildren();
    // Prepare the heading for the selected settings group.
    const heading = document.createElement('h1');
    heading.textContent = group.title;
    content.appendChild(heading);
    await group.render(content);
}

// Display the active session's activity feed.
async function renderActivityHistoryPage(content: HTMLElement) {
    // Prepare the section that holds the history and its controls.
    const shell = document.createElement('section');
    shell.className = 'activity-log-section settings-log-shell';
    shell.innerHTML = `
        <div class="activity-log-controls">
            <span id="settings-activity-count" class="activity-log-count">0 events</span>
            <button id="settings-clear-activity" class="settings-open-button" type="button">Clear</button>
        </div>
        <div id="settings-activity-list" class="activity-log-list"></div>`;
    content.appendChild(shell);

    // Locate the element that will display activity rows.
    const list = shell.querySelector<HTMLElement>('#settings-activity-list');
    // Locate the label that shows the activity count.
    const countLabel = shell.querySelector<HTMLElement>('#settings-activity-count');
    shell.querySelector('#settings-clear-activity')?.addEventListener('click', clearActivityFeedEntries);

    // Rerender the activity list when its data changes.
    const render = () => renderActivityEntriesInto(list, countLabel);
    render();
    cleanupActiveGroup = subscribeActivityFeed(render);
}

// Display diagnostic entries with severity filters.
async function renderSystemLogsPage(content: HTMLElement) {
    let filterLevel: 'all' | SystemLogLevel = 'all';
    const panel = document.createElement('section');
    panel.className = 'system-log-section settings-log-shell';
    panel.innerHTML = [
        '<div class="activity-log-controls">',
        '<span id="settings-system-log-count" class="activity-log-count">0 entries</span>',
        '<div class="log-filter-group">',
        '<button class="log-filter-btn is-active" data-level="all" type="button">All</button>',
        '<button class="log-filter-btn" data-level="error" type="button">Errors</button>',
        '<button class="log-filter-btn" data-level="warn" type="button">Warnings</button>',
        '<button class="log-filter-btn" data-level="info" type="button">Info</button>',
        '</div>',
        '<button id="settings-clear-system-logs" class="settings-open-button" type="button">Clear</button>',
        '</div>',
        '<div id="settings-system-log-list" class="system-log-list"></div>',
    ].join('');
    content.appendChild(panel);

    const listEl = panel.querySelector<HTMLElement>('#settings-system-log-list');
    const countEl = panel.querySelector<HTMLElement>('#settings-system-log-count');
    const redraw = () => renderSystemLogEntriesInto(listEl, countEl, filterLevel);

    panel.querySelector('#settings-clear-system-logs')?.addEventListener('click', clearSystemLogEntries);
    const filterBtns = panel.querySelectorAll<HTMLButtonElement>('.log-filter-btn');
    filterBtns.forEach(btn => {
        btn.addEventListener('click', () => {
            filterLevel = (btn.dataset.level ?? 'all') as 'all' | SystemLogLevel;
            filterBtns.forEach(other => other.classList.toggle('is-active', other === btn));
            redraw();
        });
    });

    redraw();
    cleanupActiveGroup = subscribeSystemLogs(redraw);
}

const chunkSizeChoices = [
    { value: 1024, label: '1 KiB' },
    { value: 4096, label: '4 KiB (Default)' },
    { value: 16384, label: '16 KiB' },
    { value: 65536, label: '64 KiB' },
    { value: 262144, label: '256 KiB' },
];

function formatFolderBytes(bytes: number): string {
    const kb = 1024;
    const mb = kb * 1024;
    const gb = mb * 1024;
    if (bytes < kb) return `${bytes} B`;
    if (bytes < mb) return `${(bytes / kb).toFixed(bytes < 10 * kb ? 1 : 0)} KB`;
    if (bytes < gb) return `${(bytes / mb).toFixed(1)} MB`;
    return `${(bytes / gb).toFixed(2)} GB`;
}

// Display the saved chunk size and automatic sync preferences.
async function renderSyncPage(content: HTMLElement) {
    // Prepare the row that holds the chunk size selector.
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

    // Prepare the row that holds the auto-sync switch.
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
    // Locate the chunk size control created in the settings row.
    const chunkSelect = chunkRow.querySelector<HTMLSelectElement>('#settings-chunk-size');
    // Locate the switch that enables automatic sync.
    const autoSyncCheckbox = autoSyncRow.querySelector<HTMLInputElement>('#settings-auto-sync');
    // Locate the note that displays the result of saving a change.
    const note = chunkRow.querySelector<HTMLElement>('#settings-sync-saved');

    // Display whether the sync preference was saved.
    const notifySyncSaved = (message: string, isError: boolean) => {
        if (!note) return;
        note.textContent = message;
        note.classList.toggle('settings-saved-error', isError);
        window.clearTimeout(savedTimer);
        // Remove successful save feedback after two seconds.
        if (!isError) savedTimer = window.setTimeout(() => { note.textContent = ''; }, 2000);
    };

    if (!hasGoBindings()) {
        if (chunkSelect) chunkSelect.value = '4096';
        return;
    }

    try {
        // Read both sync preferences together before updating the controls.
        const [chunkSize, autoSync] = await Promise.all([GetChunkSize(), GetAutoSync()]);
        // Initialize the controls from the values returned by the backend.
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

// Display the active device and its coordinator status.
async function renderDevicePage(content: HTMLElement) {
    if (!hasGoBindings()) {
        const notice = document.createElement('div');
        notice.className = 'settings-row settings-row-info';
        notice.textContent = 'Device details are available when running the desktop app.';
        content.appendChild(notice);
        return;
    }

    try {
        const reg = await GetRegistrationStatus();
        const fields: { label: string; value: string; copyable?: boolean }[] = [
            { label: 'Device Name', value: reg.deviceName || 'Not set', copyable: true },
            { label: 'Device ID', value: reg.deviceId || 'Not registered', copyable: Boolean(reg.deviceId) },
            { label: 'Role', value: reg.coordinator ? 'Coordinator' : 'Client' },
            { label: 'Local Address', value: reg.localAddress || 'Unavailable', copyable: Boolean(reg.localAddress) },
            { label: 'Coordinator Address', value: reg.coordinatorAddress || 'None', copyable: Boolean(reg.coordinatorAddress) },
            { label: 'Registration State', value: reg.registered ? `Connected (${reg.state || 'registered'})` : (reg.state || 'Not connected') },
        ];

        for (const field of fields) {
            const row = document.createElement('div');
            row.className = 'settings-row';

            const textCol = document.createElement('div');
            textCol.className = 'settings-row-text';

            const labelEl = document.createElement('p');
            labelEl.className = 'settings-row-title';
            labelEl.textContent = field.label;

            const valEl = document.createElement('p');
            valEl.className = 'settings-folder-path';
            valEl.textContent = field.value;
            textCol.append(labelEl, valEl);
            row.appendChild(textCol);

            if (field.copyable) {
                const copyBtn = document.createElement('button');
                copyBtn.type = 'button';
                copyBtn.className = 'settings-open-button settings-copy-button';
                copyBtn.append(createLucideIcon(Copy, { size: 13 }), document.createTextNode('Copy'));
                copyBtn.addEventListener('click', async () => {
                    try {
                        await navigator.clipboard.writeText(field.value);
                        const txt = copyBtn.lastChild;
                        if (txt) txt.textContent = 'Copied';
                        window.setTimeout(() => {
                            if (txt) txt.textContent = 'Copy';
                        }, 1500);
                    } catch {
                        // Clipboard blocked in restricted context.
                    }
                });
                row.appendChild(copyBtn);
            }
            content.appendChild(row);
        }
    } catch (err) {
        const errRow = document.createElement('div');
        errRow.className = 'settings-row settings-row-info';
        errRow.textContent = `Cannot load device details: ${err}`;
        content.appendChild(errRow);
    }
}

// Display the folders this installation uses.
async function renderFoldersPage(content: HTMLElement) {
    if (!hasGoBindings()) {
        // Show why managed folders require the desktop runtime.
        const emptyRow = document.createElement('div');
        emptyRow.className = 'settings-row settings-row-info';
        emptyRow.textContent = 'Folder paths are available when running the desktop app.';
        content.appendChild(emptyRow);
        return;
    }

    // Provide one status element for loading and folder actions.
    const statusBanner = document.createElement('p');
    statusBanner.className = 'settings-folder-status';
    statusBanner.hidden = true;
    content.appendChild(statusBanner);

    try {
        // Read the local paths and sizes from Go.
        const folders = await GetWorkspaceFolders();
        // Display each app folder with its path and size.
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

// Archive page: one setting row, saved once it changes
async function renderArchivePage(content: HTMLElement) {
    // Prepare the row that controls automatic archive deletion.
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

    // Display the retention lock as a separate setting.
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

    // Locate the archive retention selector after creating the row.
    const dropdown = autoDeleteRow.querySelector<HTMLSelectElement>('#archive-auto-delete');
    if (!hasGoBindings()) {
        if (dropdown) dropdown.value = 'off';
        return;
    }

    try {
        // Load the saved retention preference and lock length.
        const settings = await GetArchiveSettings();
        if (dropdown) dropdown.value = settings.autoDeleteDays;
    } catch (loadError) {
        showSaved(`Cannot load: ${loadError}`, true);
    }
    dropdown?.addEventListener('change', () => { void saveAutoDelete(dropdown.value); });
}

// Send the chosen retention period to the backend for storage.
async function saveAutoDelete(autoDeleteDays: string) {
    // Bypass saving when the archive settings binding is unavailable.
    if (!hasGoBindings()) return;
    try {
        await SaveArchiveSettings(autoDeleteDays);
        showSaved('Saved', false);
    } catch (saveError) {
        showSaved(`Couldn't save: ${saveError}`, true);
    }
}

// Compact "Saved" note next to the dropdown that disappears after 2 seconds
function showSaved(message: string, isError: boolean) {
    // Locate the archive note used for save feedback.
    const note = document.getElementById('archive-saved');
    if (!note) return;
    note.textContent = message;
    note.classList.toggle('settings-saved-error', isError);
    window.clearTimeout(savedTimer);
    if (!isError) savedTimer = window.setTimeout(() => { note.textContent = ''; }, 2000);
}
