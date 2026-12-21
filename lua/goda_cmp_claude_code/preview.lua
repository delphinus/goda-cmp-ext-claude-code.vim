-- Draws the preview of a candidate of the source claude_code in the preview
-- window of pum.vim. The Preview of the source (claudecode.go) gives this as
-- the command of the preview. It runs in the window, so the current buffer and
-- window are those of the preview.
--
-- pum.vim only sets the filetype to markdown, which conceals nothing: the **
-- of the title and the ``` lines of the code block would be shown as they
-- are. Draw it with the treesitter markdown parser and conceal them, as the
-- LSP hover window of Neovim does.
--
-- layout() is asked by the Preview before it cuts the lines: the width of the
-- preview window, and the phrases of the lines when budoux.lua
-- (https://github.com/delphinus/budoux.lua) is there.

local M = {}

local parser ---@type table|false|nil

--- The width pum.vim gives the preview window at most, or nil when pum.vim is
--- not there. The same as s:calculate_preview_dimensions() of
--- autoload/pum/popup.vim: preview_width, a third of the screen to the right
--- of the window at most. The window is narrower when its lines are.
---@return integer?
local function preview_width()
  if vim.fn.exists "*pum#_options" ~= 1 then
    return nil
  end
  local ok, opts = pcall(vim.fn["pum#_options"])
  if not ok or type(opts) ~= "table" or type(opts.preview_width) ~= "number" then
    return nil
  end
  local room = math.floor((vim.o.columns - vim.fn.win_screenpos(0)[2]) / 3)
  return math.min(math.max(20, opts.preview_width), room)
end

--- Splits each of texts into phrases with budoux.lua, or returns nil when it
--- is not there.
---@param texts string[]
---@return string[][]?
local function phrases(texts)
  if parser == nil then
    local ok, budoux = pcall(require, "budoux")
    parser = ok and budoux.load_default_japanese_parser() or false
  end
  if not parser then
    return nil
  end
  return vim.tbl_map(function(text)
    local ok, ps = pcall(parser.parse, parser, text)
    return ok and ps or {}
  end, texts)
end

--- Called by the Preview of the source (claudecode.go) through luaeval().
---@param texts string[]
---@return { width: integer?, phrases: string[][]? }
function M.layout(texts)
  return { width = preview_width(), phrases = phrases(texts) }
end

function M.render()
  local buf = vim.api.nvim_get_current_buf()
  local win = vim.api.nvim_get_current_win()
  if vim.bo[buf].filetype ~= "markdown" then
    vim.bo[buf].filetype = "markdown"
  end
  pcall(vim.treesitter.start, buf, "markdown")
  local function set_options()
    vim.wo[win].conceallevel = 2
    vim.wo[win].concealcursor = "nvic"
    vim.wo[win].linebreak = true
  end
  set_options()
  -- pum.vim sets the filetype to markdown again after this command. FileType
  -- fires even for the same value, and a ftplugin may change 'conceallevel', so
  -- set the options once more after that.
  vim.schedule(function()
    if vim.api.nvim_win_is_valid(win) then
      set_options()
    end
  end)
end

return M
