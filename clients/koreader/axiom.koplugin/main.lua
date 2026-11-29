--[[--
Axiom sync for KOReader.

Reads KOReader's own statistics database (statistics.sqlite3) and uploads new
page views to POST /api/v1/reading/koreader. The server groups them into
sessions, so this plugin only has to send raw rows; resending is harmless.

When it syncs:
  * on suspend (sleep cover / power button), on closing a book and on exit,
    if Wi-Fi is up;
  * on resume and whenever Wi-Fi connects, to flush anything missed.
An upload holds up the screen, so these only go to the network when there is
something new since the last one that worked.

It also sends the open book's table of contents (chapter titles and the
pages they start on, as KOReader lays the book out) so Axiom can show
"Chapter 12: Page 214". It's sent when it changes: a new book, or a new
layout after a font change.

Each page is sent with the UTC offset the device was set to when it was
read, so Axiom dates it by the clock you read it by. That works offline:
the offset is noted as you read and goes up with the pages, however much
later that is.

Position sync is separate: use KOReader's built-in "Progress sync" pointed at
<server>/kosync with your username and the same token as the password.
--]]--

local DataStorage = require("datastorage")
local lfs = require("libs/libkoreader-lfs")
local InfoMessage = require("ui/widget/infomessage")
local InputDialog = require("ui/widget/inputdialog")
local UIManager = require("ui/uimanager")
local WidgetContainer = require("ui/widget/container/widgetcontainer")
local logger = require("logger")
local ltn12 = require("ltn12")
local json = require("json")
local _ = require("gettext")
local T = require("ffi/util").template

local SETTINGS_KEY = "axiom"
-- Resend this much history each time, in case the statistics plugin flushed
-- rows after our last upload, or the clock was set back for another time zone.
-- The server ignores duplicates.
local OVERLAP_SECONDS = 48 * 3600
local MAX_ZONE_CHANGES = 200
local MAX_ROWS_PER_REQUEST = 4000
local TIMEOUT_SECONDS = 8
-- Quitting shouldn't hang on a slow network: what is left goes up next time.
local EXIT_TIMEOUT_SECONDS = 3

local Axiom = WidgetContainer:extend{
    name = "axiom",
    is_doc_only = false,
}

-- Optional Tailscale helper (see clients/koreader/kindle/ts.sh). When it's
-- installed, Tailscale runs only while KOReader is open, which saves battery.
local TAILSCALE = "/mnt/us/tailscale/ts.sh"
-- Present once the helper reports Tailscale connected.
local TAILSCALE_UP = "/var/tmp/axiom-tailscale-up"
-- How long after launch an automatic sync waits for Tailscale to connect.
local TAILSCALE_GRACE_SECONDS = 45

-- An upload freezes the screen until it finishes or times out, so none is
-- tried while it is bound to fail. Both are shared by the file browser's and
-- the reader's instance of the plugin.
local launched -- when KOReader started
local quitting = false -- Tailscale has been stopped on the way out

local function tailscaleInstalled()
    return lfs.attributes(TAILSCALE, "mode") == "file"
end

local function tailscale(action, wait)
    if not tailscaleInstalled() then return end
    local command = TAILSCALE .. " " .. action .. " >/dev/null 2>&1"
    if action == "start" then
        command = "(" .. command .. " && touch " .. TAILSCALE_UP .. ")"
    else
        os.remove(TAILSCALE_UP)
    end
    os.execute(command .. (wait and "" or " &"))
end

-- Minutes the device's clock was ahead of UTC at time t.
local function utcOffset(t)
    local localtime = os.date("*t", t)
    local utc = os.date("!*t", t)
    utc.isdst = localtime.isdst
    return math.floor(os.difftime(os.time(localtime), os.time(utc)) / 60 + 0.5)
end

function Axiom:init()
    self.settings = G_reader_settings:readSetting(SETTINGS_KEY) or {}
    self:noteZone()
    self.ui.menu:registerToMainMenu(self)
    quitting = false
    -- Opening and closing books makes new instances: start Tailscale only once.
    if not launched then
        launched = os.time()
        os.remove(TAILSCALE_UP) -- may be left from a run that crashed
        if self.settings.tailscale ~= false then
            tailscale("start")  -- no-op if it's already running
        end
    end
end

-- The file browser and the reader each have their own instance of this
-- plugin; re-read the shared settings so neither overwrites the other.
function Axiom:reload()
    self.settings = G_reader_settings:readSetting(SETTINGS_KEY) or self.settings
end

function Axiom:save()
    G_reader_settings:saveSetting(SETTINGS_KEY, self.settings)
end

-- Keep a history of the device's UTC offset: pages are uploaded later, maybe
-- after the time zone has changed again, and each needs the offset of its time.
function Axiom:noteZone()
    local now = os.time()
    local offset = utcOffset(now)
    local last = self.settings.zones and self.settings.zones[#self.settings.zones]
    if last and last.offset == offset then return end
    self:reload()
    local zones = self.settings.zones or {}
    last = zones[#zones]
    if not last or last.offset ~= offset then
        table.insert(zones, { since = now, offset = offset })
        if #zones > MAX_ZONE_CHANGES then table.remove(zones, 1) end
        self.settings.zones = zones
        self:save()
    end
end

-- The offset in force at time t, or nil for reading older than the history
-- (Axiom then dates it in your home time zone).
function Axiom:offsetAt(t)
    local zones = self.settings.zones or {}
    for i = #zones, 1, -1 do
        -- A few seconds' grace: a change is noted just as its first page opens.
        if zones[i].since <= t + 5 then return zones[i].offset end
    end
end

function Axiom:tailscaleConnecting()
    return self.settings.tailscale ~= false and tailscaleInstalled()
        and os.time() - launched < TAILSCALE_GRACE_SECONDS
        and not lfs.attributes(TAILSCALE_UP, "mode")
end

-- Try again later, once however often it's asked for.
function Axiom:retryIn(seconds)
    if self.retry_scheduled then return end
    self.retry_scheduled = true
    UIManager:scheduleIn(seconds, function()
        self.retry_scheduled = false
        self:sync("retry")
    end)
end

function Axiom:isConfigured()
    return self.settings.server and self.settings.server ~= ""
        and self.settings.token and self.settings.token ~= ""
end

local function isOnline()
    local ok, NetworkMgr = pcall(require, "ui/network/manager")
    if not ok then return false end
    if NetworkMgr.isOnline then return NetworkMgr:isOnline() end
    if NetworkMgr.isConnected then return NetworkMgr:isConnected() end
    return false
end

-- Make sure the statistics plugin has written its in-memory page views.
function Axiom:flushStatistics()
    local stats = self.ui and self.ui.statistics
    if stats and stats.insertDB then
        local ok, err = pcall(stats.insertDB, stats)
        if not ok then logger.warn("axiom: statistics flush failed", err) end
    end
end

-- Changes whenever the statistics plugin records a page.
function Axiom:statisticsMark()
    local SQ3 = require("lua-ljsqlite3/init")
    local conn = SQ3.open(DataStorage:getSettingsDir() .. "/statistics.sqlite3")
    local ok, mark = pcall(function()
        local stmt = conn:prepare("SELECT COUNT(*), MAX(rowid) FROM page_stat_data;")
        local row = stmt:step()
        stmt:close()
        return tostring(tonumber(row[1])) .. ":" .. tostring(tonumber(row[2]))
    end)
    pcall(conn.close, conn)
    if not ok then error(mark, 0) end
    return mark
end

function Axiom:readRows(since)
    local SQ3 = require("lua-ljsqlite3/init")
    local db_path = DataStorage:getSettingsDir() .. "/statistics.sqlite3"
    local conn = SQ3.open(db_path)
    -- The statistics plugin may be writing, so any step can fail: close the
    -- database either way.
    local ok, books, max_time, count = pcall(self.queryRows, self, conn, since)
    pcall(conn.close, conn)
    if not ok then error(books, 0) end
    return books, max_time, count
end

function Axiom:queryRows(conn, since)
    local books = {}
    local order = {}
    local max_time = since
    local count = 0
    local stmt = conn:prepare([[
        SELECT b.md5, b.title, b.authors, b.pages,
               p.page, p.start_time, p.duration, p.total_pages
        FROM page_stat_data p JOIN book b ON b.id = p.id_book
        WHERE p.start_time > ? AND b.md5 IS NOT NULL
        ORDER BY p.start_time
        LIMIT ?;
    ]])
    stmt:bind(since, MAX_ROWS_PER_REQUEST)
    local row = stmt:step()
    while row do
        local md5 = tostring(row[1])
        local book = books[md5]
        if not book then
            book = {
                md5 = md5,
                title = row[2] and tostring(row[2]) or "",
                authors = row[3] and tostring(row[3]) or "",
                total_pages = tonumber(row[4]),
                page_stats = {},
            }
            books[md5] = book
            table.insert(order, book)
        end
        local start_time = tonumber(row[6])
        table.insert(book.page_stats, {
            page = tonumber(row[5]),
            start_time = start_time,
            duration = tonumber(row[7]),
            total_pages = tonumber(row[8]),
            utc_offset = self:offsetAt(start_time),
        })
        if start_time > max_time then max_time = start_time end
        count = count + 1
        row = stmt:step()
    end
    stmt:close()
    return order, max_time, count
end

function Axiom:post(path, body, timeout)
    local url = self.settings.server:gsub("/+$", "") .. path
    local http = url:match("^https://") and require("ssl.https") or require("socket.http")
    local socketutil = require("socketutil")
    timeout = timeout or TIMEOUT_SECONDS
    socketutil:set_timeout(timeout, timeout * 2)
    local response = {}
    local _ok, code = http.request{
        url = url,
        method = "POST",
        headers = {
            ["Authorization"] = "Bearer " .. self.settings.token,
            ["Content-Type"] = "application/json",
            ["Content-Length"] = tostring(#body),
        },
        source = ltn12.source.string(body),
        sink = ltn12.sink.table(response),
    }
    socketutil:reset_timeout()
    return tonumber(code), table.concat(response)
end

-- The open book's table of contents, ready to send, or nil (no book open,
-- no TOC). `key` changes when the chapters or the layout change.
function Axiom:currentTOC()
    local ui = self.ui
    if not (ui and ui.document and ui.toc) then return nil end
    local ok = pcall(ui.toc.fillToc, ui.toc)
    local toc = ok and ui.toc.toc
    if not toc or #toc == 0 then return nil end
    local md5 = ui.doc_settings and ui.doc_settings:readSetting("partial_md5_checksum")
    if not md5 then
        local util = require("util")
        md5 = util.partialMD5 and util.partialMD5(ui.document.file)
    end
    local pages = ui.document:getPageCount()
    if not md5 or not pages or pages <= 0 then return nil end
    local entries = {}
    for _, t in ipairs(toc) do
        if t.title and tonumber(t.page) then
            table.insert(entries, { title = t.title, page = tonumber(t.page), depth = tonumber(t.depth) or 1 })
        end
    end
    if #entries == 0 then return nil end
    local props = ui.doc_props or {}
    return {
        md5 = md5,
        key = pages .. ":" .. #entries .. ":" .. entries[#entries].page,
        payload = {
            md5 = md5,
            title = props.display_title or props.title or "",
            authors = props.authors or "",
            total_pages = pages,
            toc = entries,
        },
    }
end

-- Remember the open book's table of contents until it has been sent, so a
-- later sync from the file browser (no book open) still sends it.
function Axiom:captureTOC()
    if not (self.ui and self.ui.document) then return end
    local ok, toc = pcall(self.currentTOC, self)
    if not ok then
        logger.warn("axiom: reading table of contents failed", toc)
        self:reload()
        self.settings.toc_status = T(_("Chapters: error %1"), tostring(toc):sub(1, 60))
        self:save()
        return
    end
    if not toc then return end
    self:reload()
    self.settings.toc_sent = self.settings.toc_sent or {}
    if self.settings.toc_sent[toc.md5] == toc.key then return end
    self.settings.toc_pending = self.settings.toc_pending or {}
    self.settings.toc_pending[toc.md5] = { key = toc.key, payload = toc.payload }
    self:save()
end

-- Send every table of contents captured but not yet accepted by Axiom.
function Axiom:sendTOCs(timeout)
    local pending = self.settings.toc_pending or {}
    self.settings.toc_sent = self.settings.toc_sent or {}
    for md5, item in pairs(pending) do
        local okp, code, body = pcall(self.post, self, "/api/v1/reading/koreader/toc", json.encode(item.payload), timeout)
        if okp and code == 200 then
            pending[md5] = nil
            self.settings.toc_sent[md5] = item.key
            self.settings.toc_status = T(_("Chapters: sent %1 for %2 at %3"), #item.payload.toc,
                (item.payload.title or ""):sub(1, 24), os.date("%H:%M"))
            logger.info("axiom: sent table of contents", md5, #item.payload.toc)
        else
            local why = okp and (tostring(code) .. " " .. tostring(body):sub(1, 60)) or tostring(code)
            self.settings.toc_status = T(_("Chapters: failed %1"), why)
            logger.warn("axiom: table of contents upload failed", why)
        end
    end
    self.settings.toc_pending = pending
    self:save()
end

-- Upload everything newer than the last successful sync. Returns rows sent.
function Axiom:sync(reason, interactive)
    if self.syncing then return 0 end
    if not interactive then
        -- Closing the book on the way out: the pages go up next time.
        if quitting then return 0 end
        if self:tailscaleConnecting() then
            self:retryIn(10)
            return 0
        end
    end
    if not self:isConfigured() then
        if interactive then
            UIManager:show(InfoMessage:new{ text = _("Set the server and token first.") })
        end
        return 0
    end
    if not isOnline() then
        logger.dbg("axiom: offline, will retry later (" .. reason .. ")")
        if interactive then
            UIManager:show(InfoMessage:new{ text = _("Not connected to Wi-Fi.") })
        end
        return 0
    end

    self.syncing = true
    local ok, result = pcall(self.upload, self, reason, interactive)
    -- Whatever happened, the next sync must be able to run.
    self.syncing = false
    if ok then return result end
    logger.warn("axiom: sync failed (" .. reason .. ")", result)
    self:reload()
    -- Without the "file:line:" in front, so the reason fits on screen.
    local why = tostring(result):gsub("^.-:%d+: ", ""):sub(1, 60)
    self.settings.last_error = T(_("%1 at %2"), why, os.date("%Y-%m-%d %H:%M"))
    self:save()
    if interactive then
        UIManager:show(InfoMessage:new{ text = T(_("Sync failed: %1"), why) })
    end
    return 0
end

function Axiom:upload(reason, interactive)
    self:reload()
    self:noteZone()
    self:flushStatistics()
    self:captureTOC()
    local mark = self:statisticsMark()
    if not interactive and mark == self.settings.uploaded
        and not next(self.settings.toc_pending or {}) then
        return 0 -- nothing new: stay off the network
    end
    local timeout = reason == "exit" and EXIT_TIMEOUT_SECONDS or nil
    local total = 0
    local watermark = tonumber(self.settings.watermark) or 0
    -- A watermark ahead of the clock means the clock was set back.
    local since = math.max(0, math.min(watermark, os.time()) - OVERLAP_SECONDS)
    local device = self.settings.device_name or "KOReader"

    while true do
        local books, max_time, count = self:readRows(since)
        if count == 0 then break end

        local ok, code, body = pcall(self.post, self, "/api/v1/reading/koreader",
            json.encode({ device = device, books = books }), timeout)
        if not ok or code ~= 200 then
            if ok and code == nil then
                -- Server not reachable yet (Wi-Fi or Tailscale still coming
                -- up, e.g. right after KOReader starts): not an error, retry.
                logger.info("axiom: server unreachable, retrying in 60 s (" .. reason .. ")")
                if self.settings.tailscale ~= false and not quitting and reason ~= "exit" then
                    tailscale("start") -- in case it stopped
                end
                self:retryIn(60)
                if interactive then
                    UIManager:show(InfoMessage:new{ text = _("Can't reach the server yet; will retry in a minute.") })
                end
                return total
            end
            logger.warn("axiom: upload failed", code, body)
            self.settings.last_error = T(_("HTTP %1 at %2"), tostring(code), os.date("%Y-%m-%d %H:%M"))
            self:save()
            if interactive then
                UIManager:show(InfoMessage:new{ text = T(_("Sync failed: %1"), tostring(code)) })
            end
            return total
        end

        total = total + count
        watermark = math.max(watermark, max_time)
        since = max_time
        if count < MAX_ROWS_PER_REQUEST then break end
    end

    self:sendTOCs(timeout)

    self.settings.uploaded = mark
    self.settings.watermark = watermark
    self.settings.last_sync = os.date("%Y-%m-%d %H:%M")
    self.settings.last_error = nil
    self:save()
    logger.info("axiom: synced", total, "rows (" .. reason .. ")")
    if interactive then
        UIManager:show(InfoMessage:new{ text = T(_("Synced %1 page views."), total) })
    end
    return total
end

-- Events --------------------------------------------------------------------

function Axiom:onPageUpdate() self:noteZone() end

function Axiom:onSuspend()
    self:noteZone()
    self:sync("suspend")
end
function Axiom:onReaderReady()
    -- A book was opened: keep its chapters, send them soon (layout settled).
    self:noteZone()
    UIManager:scheduleIn(5, function()
        self:captureTOC()
        self:sync("open")
    end)
end
function Axiom:onCloseDocument()
    self:captureTOC() -- even offline: it waits for the next sync
    self:sync("close")
end
function Axiom:onExit()
    self:sync("exit")
    if self.settings.tailscale ~= false then
        quitting = true -- the book closes after this, with no way to upload
        tailscale("stop", true)
    end
end
function Axiom:onResume()
    self:noteZone()
    -- Wi-Fi usually needs a few seconds after wake.
    UIManager:scheduleIn(15, function() self:sync("resume") end)
end
function Axiom:onNetworkConnected()
    UIManager:scheduleIn(2, function() self:sync("network") end)
end

-- Menu ----------------------------------------------------------------------

function Axiom:editSetting(key, title, hint)
    local dialog
    dialog = InputDialog:new{
        title = title,
        input = self.settings[key] or "",
        input_hint = hint,
        buttons = {{
            { text = _("Cancel"), id = "close", callback = function() UIManager:close(dialog) end },
            { text = _("Save"), is_enter_default = true, callback = function()
                self.settings[key] = dialog:getInputText()
                self:save()
                UIManager:close(dialog)
            end },
        }},
    }
    UIManager:show(dialog)
    dialog:onShowKeyboard()
end

function Axiom:addToMainMenu(menu_items)
    menu_items.axiom = {
        text = _("Axiom sync"),
        sorting_hint = "tools",
        sub_item_table = {
            {
                text = _("Sync now"),
                callback = function() self:sync("manual", true) end,
            },
            {
                text = _("Server URL"),
                keep_menu_open = true,
                callback = function()
                    self:editSetting("server", _("Server URL"), "https://axiom.your-tailnet.ts.net")
                end,
            },
            {
                text = _("API token (write)"),
                keep_menu_open = true,
                callback = function()
                    self:editSetting("token", _("API token"), "axm_…")
                end,
            },
            {
                text = _("Device name"),
                keep_menu_open = true,
                callback = function()
                    self:editSetting("device_name", _("Device name"), "Kindle")
                end,
            },
            {
                text_func = function()
                    if self.settings.last_error then
                        return T(_("Last error: %1"), self.settings.last_error)
                    end
                    return T(_("Last sync: %1"), self.settings.last_sync or _("never"))
                end,
                enabled_func = function() return false end,
            },
            {
                text_func = function()
                    return self.settings.toc_status or _("Chapters: not sent yet (open a book)")
                end,
                enabled_func = function() return false end,
            },
            {
                text_func = function()
                    local offset = utcOffset(os.time())
                    local sign = offset < 0 and "-" or "+"
                    offset = math.abs(offset)
                    return T(_("Reading dated at UTC%1"),
                        string.format("%s%02d:%02d", sign, math.floor(offset / 60), offset % 60))
                end,
                enabled_func = function() return false end,
            },
            {
                text = _("Run Tailscale while KOReader is open"),
                enabled_func = function()
                    return lfs.attributes(TAILSCALE, "mode") == "file"
                end,
                checked_func = function() return self.settings.tailscale ~= false end,
                callback = function()
                    self.settings.tailscale = self.settings.tailscale == false
                    self:save()
                    tailscale(self.settings.tailscale and "start" or "stop")
                end,
            },
            {
                text = _("Resend all history"),
                callback = function()
                    self.settings.watermark = 0
                    self.settings.uploaded = nil
                    self:save()
                    self:sync("full", true)
                end,
            },
        },
    }
end

return Axiom
