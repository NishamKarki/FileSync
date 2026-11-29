// Author: Santosh Tripathee
// Settings page in the Windows Settings layout: back arrow and "Settings" header,
// group navigation on the left, and the selected group's rows on the right.

import { GetArchiveSettings, GetWorkspaceFolders, OpenWorkspaceFolder, SaveArchiveSettings } from '../wailsjs/go/main/App';
import { Archive, ArrowLeft, Clock, Folder, Lock, ScrollText, Terminal, createLucideIcon } from './icons';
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

function hasGoBindings(): boolean {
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
    { id: 'folders', title: 'Folders', icon: Folder, render: renderFoldersPage },
    { id: 'archive', title: 'Archive', icon: Archive, render: renderArchivePage },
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
        if (keyEvent.key === 'Escape' && settingsPage && !settingsPage.hidden) closeSettingsPage();
    });
}

function openSettingsPage() {
    if (!settingsPage) return;
    settingsPage.hidden = false;
    renderNav();
    void showGroup(selectedGroupID);
    document.getElementById('settings-back')?.focus();
}

function closeSettingsPage() {
    cleanupActiveGroup?.();
    cleanupActiveGroup = null;
    if (settingsPage) settingsPage.hidden = true;
    settingsButton?.focus();
}

// Left list of groups, with the open one highlighted
function renderNav() {
    const nav = document.getElementById('settings-nav');
    if (!nav) return;
    nav.replaceChildren();
    for (const group of settingsGroups) {
        const item = document.createElement('button');
        item.type = 'button';
        item.className = 'settings-nav-item';
        item.classList.toggle('selected', group.id === selectedGroupID);

        const iconWrap = document.createElement('span');
        iconWrap.className = 'settings-icon';
        iconWrap.appendChild(createLucideIcon(group.icon, { size: 16 }));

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

async function showGroup(groupID: string) {
    cleanupActiveGroup?.();
    cleanupActiveGroup = null;
    const content = document.getElementById('settings-content');
    const group = settingsGroups.find(settingsGroup => settingsGroup.id === groupID);
    if (!content || !group) return;
    content.replaceChildren();
    const heading = document.createElement('h1');
    heading.textContent = group.title;
    content.appendChild(heading);
    await group.render(content);
}

async function renderActivityHistoryPage(content: HTMLElement) {
    const shell = document.createElement('section');
    shell.className = 'activity-log-section settings-log-shell';
    shell.innerHTML = `
        <div class="activity-log-controls">
            <span id="settings-activity-count" class="activity-log-count">0 events</span>
            <button id="settings-clear-activity" class="settings-open-button" type="button">Clear</button>
        </div>
        <div id="settings-activity-list" class="activity-log-list"></div>`;
    content.appendChild(shell);

    const list = shell.querySelector<HTMLElement>('#settings-activity-list');
    const countLabel = shell.querySelector<HTMLElement>('#settings-activity-count');
    shell.querySelector('#settings-clear-activity')?.addEventListener('click', clearActivityFeedEntries);

    const render = () => renderActivityEntriesInto(list, countLabel);
    render();
    cleanupActiveGroup = subscribeActivityFeed(render);
}

async function renderSystemLogsPage(content: HTMLElement) {
    let activeFilter: 'all' | SystemLogLevel = 'all';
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

    const list = shell.querySelector<HTMLElement>('#settings-system-log-list');
    const countLabel = shell.querySelector<HTMLElement>('#settings-system-log-count');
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

async function renderFoldersPage(content: HTMLElement) {
    if (!hasGoBindings()) {
        const emptyRow = document.createElement('div');
        emptyRow.className = 'settings-row settings-row-info';
        emptyRow.textContent = 'Folder paths are available when running the desktop app.';
        content.appendChild(emptyRow);
        return;
    }

    const statusBanner = document.createElement('p');
    statusBanner.className = 'settings-folder-status';
    statusBanner.hidden = true;
    content.appendChild(statusBanner);

    try {
        const folders = await GetWorkspaceFolders();
        for (const folder of folders) {
            const row = document.createElement('div');
            row.className = 'settings-row';

            const iconWrap = document.createElement('span');
            iconWrap.className = 'settings-icon';
            iconWrap.appendChild(createLucideIcon(Folder, { size: 16 }));

            const textWrap = document.createElement('div');
            textWrap.className = 'settings-row-text';
            const title = document.createElement('p');
            title.className = 'settings-row-title';
            title.textContent = folder.label;
            const pathText = document.createElement('p');
            pathText.className = 'settings-folder-path';
            pathText.textContent = folder.path;
            pathText.title = folder.path;
            textWrap.append(title, pathText);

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

            row.append(iconWrap, textWrap, openButton);
            content.appendChild(row);
        }
    } catch (loadError) {
        statusBanner.textContent = `Cannot load folder paths: ${loadError}`;
        statusBanner.hidden = false;
    }
}

// Archive page: one setting row, saved as soon as it changes
async function renderArchivePage(content: HTMLElement) {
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

    const dropdown = autoDeleteRow.querySelector<HTMLSelectElement>('#archive-auto-delete');
    if (!hasGoBindings()) {
        if (dropdown) dropdown.value = 'off';
        return;
    }

    try {
        const settings = await GetArchiveSettings();
        if (dropdown) dropdown.value = settings.autoDeleteDays;
    } catch (loadError) {
        showSaved(`Cannot load: ${loadError}`, true);
    }
    dropdown?.addEventListener('change', () => { void saveAutoDelete(dropdown.value); });
}

async function saveAutoDelete(autoDeleteDays: string) {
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
    const note = document.getElementById('archive-saved');
    if (!note) return;
    note.textContent = message;
    note.classList.toggle('settings-saved-error', isError);
    window.clearTimeout(savedTimer);
    if (!isError) savedTimer = window.setTimeout(() => { note.textContent = ''; }, 2000);
}
