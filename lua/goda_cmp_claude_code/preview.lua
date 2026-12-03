-- Draws the preview of a candidate of the source claude_code in the preview
-- window of pum.vim. The Preview of the source (claudecode.go) gives this as
-- the command of the preview. It runs in the window, so the current buffer and
-- window are those of the preview.
--
-- pum.vim only sets the filetype to markdown, which conceals nothing: the **
-- of the title and the ``` lines of the code block would be shown as they
-- are. Draw it with the treesitter markdown parser and conceal them, as the
-- LSP hover window of Neovim does.

local M = {}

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
