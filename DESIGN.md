# hoist — Terminal UI Design Specification

Implementation-ready UI specification for **hoist**, a Go CLI/TUI (`bubbletea` + `lipgloss` + `bubbles`) for deploying git-tracked changes and browsing remote webroots over FTP, FTPS, and SFTP without SSH shell access.

---

## 1. Design Principles

1. **Target Server Above Everything.** Every interactive screen pins a high-visibility Target Banner showing environment (`LIVE` / `STAGING`), protocol, `user@host:port`, remote path, config source, and credential source. It never scrolls away.
2. **Proportional Friction for Irreversible Actions.** Uploading overwrites live client files with no shell rollback. Live targets require typing the target hostname to confirm; remote deletes are disabled by default and require explicit opt-in.
3. **Calm Operational Craft.** Borrow OpenCode's flat left-accent cards, hairline dividers, and compact bottom keybar, plus Divekit's strict light/dark adaptive color pairs and `NO_COLOR` discipline — with hoist's own maritime-industrial palette (Harbour Steel + Signal Amber + Crimson Live Guard).
4. **Zero Layout Jitter.** Moving selection, toggling checkboxes, or switching focus never shifts column widths or text horizontally.
5. **First-Class Plain / Non-TTY Parity.** Piped output, CI logs, `TERM=dumb`, and `NO_COLOR` emit clean, deterministic, script-parseable lines with identical safety gates.

---

## 2. Visual Language

### 2.1 Color System

All colors are defined once in `internal/ui/theme` using `lipgloss.AdaptiveColor{Light, Dark}`.

- **Override env var:** `HOIST_COLOR_SCHEME=auto|light|dark` (invalid values fall back to `auto`).
- **`NO_COLOR` compliance:** When `NO_COLOR` is present in the environment (even empty, per no-color.org), every `TerminalColor` resolves to `lipgloss.NoColor{}`. Hierarchy relies on `Bold`, `Faint`, `Reverse`, borders, and explicit text tags (`[LIVE]`, `[+]`, `[~]`, `[-]`).
- **Paired surface rule:** Never set a `Background` without setting its paired `On*` `Foreground`. Default body text leaves both foreground and background unset so it inherits the user's terminal theme.

| Token | Light Hex | Dark Hex | `NO_COLOR` | Usage |
| :--- | :--- | :--- | :--- | :--- |
| `Primary` | `#0369A1` | `#38BDF8` | `NoColor` + Bold | App title, focused pane borders, active selection accent, directory names |
| `OnPrimary` | `#FFFFFF` | `#082F49` | `NoColor` + Reverse | Text on `Primary` fill (active pill, selected button) |
| `Accent` | `#C2410C` | `#FB923C` | `NoColor` + Bold | Staging/caution banner bar, upload CTA highlight, active progress lead |
| `OnAccent` | `#FFFFFF` | `#1C1917` | `NoColor` + Reverse | Text on `Accent` fill |
| `Danger` | `#B91C1C` | `#F87171` | `NoColor` + Bold | `LIVE` target border/badge, remote deletes (`D`), errors, host-confirm gate |
| `OnDanger` | `#FFFFFF` | `#18181B` | `NoColor` + Reverse | Text on `Danger` fill (`LIVE` badge, armed delete pill) |
| `Success` | `#047857` | `#34D399` | `NoColor` + Bold | Added files (`A`), uploaded checkmarks, verified auth, clean summary |
| `OnSuccess` | `#FFFFFF` | `#022C22` | `NoColor` + Reverse | Text on `Success` fill |
| `Warning` | `#92400E` | `#FACC15` | `NoColor` + Bold | Modified files (`M`), plaintext `FTP` badge, dirty working tree notice |
| `OnWarning` | `#FFFFFF` | `#1C1917` | `NoColor` + Reverse | Text on `Warning` fill |
| `Info` | `#1D4ED8` | `#60A5FA` | `NoColor` | Renamed files (`R`), metadata labels, download notices |
| `OnInfo` | `#FFFFFF` | `#0B1220` | `NoColor` + Reverse | Text on `Info` fill |
| `Surface` | `#F4F4F5` | `#181B22` | `NoColor` | Pinned header/footer fill, modal interiors, preview pane header |
| `SurfaceRaised` | `#E4E4E7` | `#232834` | `NoColor` + Reverse | Selected list row background (paired with `OnSurface`) |
| `SurfaceDanger` | `#FEE2E2` | `#3B1518` | `NoColor` | `LIVE` Target Banner background wash |
| `OnSurfaceDanger` | `#991B1B` | `#FECACA` | `NoColor` + Bold | Text on `SurfaceDanger` |
| `SurfaceWarning` | `#FEF3C7` | `#33260F` | `NoColor` | `STAGING` banner / dirty-tree / plaintext-FTP wash |
| `OnSurfaceWarning` | `#92400E` | `#FDE68A` | `NoColor` + Bold | Text on `SurfaceWarning` |
| `OnSurface` | `#18181B` | `#E4E7EC` | `NoColor` | Primary text on `Surface` / `SurfaceRaised` |
| `Muted` | `#52525B` | `#9CA3AF` | `NoColor` + Faint | Secondary metadata, directory prefix of paths, inactive key labels |
| `Subtle` | `#71717A` | `#6B7280` | `NoColor` + Faint | Tree guide lines, line numbers, hairlines, queued dots |
| `Border` | `#D4D4D8` | `#2E3545` | `NoColor` + Faint | Unfocused pane dividers, modal resting borders |
| `BorderActive` | `#0369A1` | `#38BDF8` | `NoColor` + Bold | Focused pane borders, active textinput borders |

#### Environment & Protocol Badge Semantics

- **LIVE / Production** (default when profile is not explicitly marked `env: staging` or `env: dev`): `BadgeLive` (`Danger` bg / `OnDanger` fg) + `SurfaceDanger` banner wash + `┃` `Danger` left bar.
- **STAGING / Dev** (`env: staging`, `env: dev`, or `safe: true`): `BadgeStaging` (`Accent` bg / `OnAccent` fg) + `Surface` banner wash + `┃` `Accent` left bar.
- **Plaintext FTP** (`protocol: ftp` without TLS): inline `BadgePlaintext` (`! FTP PLAINTEXT`, `Warning` bg / `OnWarning` fg) directly adjacent to the protocol URL.

### 2.2 Typography, Weights & Path Formatting

Terminal typography relies on weight, opacity, and spatial alignment rather than font scaling.

| Role | Style | Notes |
| :--- | :--- | :--- |
| Brand / App name | `Bold`, `Primary` | `hoist` in top-left app bar |
| Screen / Modal title | `Bold`, terminal default fg | Never ALL-CAPS except 1-word status badges |
| Target host + remote root | `Bold`, `OnSurfaceDanger` / `OnSurface` | Hostname is always `Bold`; protocol and port are regular weight |
| File path — directory prefix | `Muted` + `Faint(true)` | e.g., `wp-content/themes/acme/` dimmed so the eye locks onto the filename |
| File path — basename | `Bold` (on focused/selected) or default fg | e.g., `functions.php` crisp at full contrast |
| Sizes, counts, percentages | Right-aligned tabular (`%7s`, `%3d%%`) | Fixed width columns; `1.4 KB`, `142 KB`, `2.8 MB` |
| Keycap hints in footer | Key `Bold` default fg, label `Muted` | e.g., **enter** `confirm` · **space** `toggle` |
| Muted / Disabled rows | `Faint(true)` + `Subtle` | Unchecked files & disarmed deletes use strikethrough only if supported, otherwise `[ ]` + `Faint` |

**Truncation rules:**
- **Remote paths in narrow headers:** Middle-truncate (`/var/www/…/acme/httpdocs`), NEVER truncate the `LIVE` badge or the `host` name.
- **File paths in tables:** Left-truncate directory segments (`…/themes/acme/header.php`) so the filename is always preserved.

### 2.3 Borders, Surfaces & Chrome

Restrained chrome avoids the "double-walled spreadsheet" look:

1. **Thick Left Bar (`┃`, `lipgloss.ThickBorder()`, left only):** Primary structural container for the Target Banner, Notice strips, Result cards, and Active confirmation dock. Carries semantic color cleanly without boxing every side.
2. **Hairline Horizontal Divider (`─`):** Separates the App Bar, table header, and Footer Bar (`Subtle` / `Border` color).
3. **Vertical Split Divider (`│`):** Separates Tree and Preview panes in the Remote Browser (`Border` when neutral, `BorderActive` highlight on the focused pane header).
4. **Rounded Box (`╭─╮│╰─╯`, `lipgloss.RoundedBorder()`):** Reserved strictly for **modal overlays** (Live Host Confirmation Gate, Credential Prompt, Download/Overwrite Dialog, Full Help Overlay) so overlays unmistakably float above the workspace.
5. **No nested boxes:** Never place a 4-sided box inside another 4-sided box.

### 2.4 Spacing & Responsive Breakpoints

- **Outer margin:** `1` column horizontal padding inside full-screen bands (`Padding(0, 1)`).
- **Row gutters:** `2` spaces between columns; `1` space between checkbox and status letter.
- **Selection stability:** Every list row reserves a 2-char left cursor gutter (`▸ ` focused, `  ` unfocused) so moving the cursor never shifts columns.

| Terminal Size | Layout Mode | Behavior |
| :--- | :--- | :--- |
| `≥ 96` cols × `≥ 26` rows | **Wide** (reference: `100×30`) | Full target metadata on 2 banner lines; two-pane Remote Browser (42% tree / 58% preview); full footer hints |
| `80–95` cols × `24–25` rows | **Standard** (reference: `80×24`) | Abbreviated metadata labels; single-pane toggleable Remote Browser (`Tree` ↔ `Preview`); compact footer hints |
| `60–79` cols × `18–23` rows | **Compact** | Hide file mtime/size secondary columns if needed; middle-truncate remote path; keep Target Banner & host intact |
| `< 60` cols or `< 18` rows | **Too Small Guard** | Render centered minimal message: `Terminal too small (52x14). Resize to at least 60x18 or run with --plain.` |

### 2.5 Iconography & Glyphs

Every Unicode glyph has a 1-to-1 width-safe ASCII fallback used when `HOIST_ASCII=1`, `LC_ALL=C`, or non-TTY `--plain` mode is active.

| Semantic Meaning | Unicode | Codepoint | ASCII | Color Token |
| :--- | :--- | :--- | :--- | :--- |
| Active cursor | `▸` | `U+25B8` | `>` | `Primary` |
| Checked / included | `✓` | `U+2713` | `x` (in `[x]`) | `Success` |
| Unchecked / excluded | `·` | `U+00B7` | ` ` (in `[ ]`) | `Subtle` |
| Upload complete | `✓` | `U+2713` | `OK` | `Success` |
| Transfer failed | `✗` | `U+2717` | `ERR` | `Danger` |
| Warning / notice | `!` | `U+0021` | `!` | `Warning` |
| Queued / pending | `○` | `U+25CB` | `.` | `Subtle` |
| Active spinner | `⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏` | Braille | `-\|/` | `Primary` |
| Upload arrow | `↑` | `U+2191` | `^` | `Accent` |
| Download arrow | `↓` | `U+2193` | `v` | `Primary` |
| Remote delete | `×` | `U+00D7` | `-` | `Danger` |
| Folder expanded | `▾` | `U+25BE` | `v` | `Primary` |
| Folder collapsed | `▸` | `U+25B8` | `>` | `Muted` |
| Key / credential lock | `⚿` or `•` | `U+26BF` / masked `•` | `*` | `Success` / `Muted` |
| Separator dot | `·` | `U+00B7` | `\|` | `Subtle` |
| Left accent bar | `┃` | `U+2503` | `\|` | Semantic |
| Hairline rule | `─` | `U+2500` | `-` | `Border` |
| Progress filled / empty | `█` / `░` | `U+2588` / `U+2591` | `#` / `-` | `Primary`→`Accent` / `Border` |

File diff badges always use a fixed 1-character uppercase letter (`A` Add / `M` Modify / `D` Delete / `R` Rename) so colorblind and `NO_COLOR` users never rely on color alone.

---

## 3. Screen Layouts

All wide mockups are sized to **100×30** (max 100 columns, ≤ 30 rows) and compact mockups to **80×24** (max 80 columns, ≤ 24 rows).

### 3.1 Upload Review & Confirm Screen

#### Wide (`100×30`) — Review State (LIVE Target)

```text
 hoist  push                                                   acme-shop · main..HEAD (4 commits)   
────────────────────────────────────────────────────────────────────────────────────────────────────
┃  LIVE   sftp://deploy@ftp.acme-shop.invalid:22/var/www/vhosts/acme/httpdocs                            
┃         profile: prod (.vscode/sftp.json)   auth: macOS Keychain ✓   base: main (a8f31c2)         
────────────────────────────────────────────────────────────────────────────────────────────────────
┃ ! Working tree has 2 uncommitted files not in git diff (press u to inspect/include)               

  FILES TO UPLOAD   5 of 5 selected · 184.2 KB                   [ ] Remote deletes (2 excluded)    
  ────────────────────────────────────────────────────────────────────────────────────────────────  
  ▸ [✓]  M  wp-content/themes/acme/functions.php                                           12.4 KB  
    [✓]  M  wp-content/themes/acme/header.php                                               4.1 KB  
    [✓]  A  wp-content/themes/acme/assets/css/checkout.min.css                             48.7 KB  
    [✓]  A  wp-content/themes/acme/assets/js/checkout.min.js                              116.8 KB  
    [✓]  M  wp-content/themes/acme/style.css                                                2.2 KB  

  EXCLUDED REMOTE DELETES   (off by default — press d to opt in)                                    
    [ ]  D  wp-content/themes/acme/assets/css/legacy-cart.css                               delete  
    [ ]  D  wp-content/themes/acme/templates/old-banner.php                                 delete  

                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
┃ READY  Upload 5 files (184.2 KB) · 0 deletes → ftp.acme-shop.invalid (LIVE)         [ enter Confirm ]  
────────────────────────────────────────────────────────────────────────────────────────────────────
 enter confirm · space toggle · a all/none · d deletes (off) · / filter · p profile · ? help · q    
```

#### Wide (`100×30`) — LIVE Host Confirmation Modal (after pressing `enter`)

```text
 hoist  push                                                   acme-shop · main..HEAD (4 commits)   
────────────────────────────────────────────────────────────────────────────────────────────────────
┃  LIVE   sftp://deploy@ftp.acme-shop.invalid:22/var/www/vhosts/acme/httpdocs                            
┃         profile: prod (.vscode/sftp.json)   auth: macOS Keychain ✓   base: main (a8f31c2)         
────────────────────────────────────────────────────────────────────────────────────────────────────
                                                                                                    
                                                                                                    
                    ╭──────────────────────────────────────────────────────────╮                    
                    │  LIVE  Confirm Production Upload                         │                    
                    │                                                          │                    
                    │  Target   sftp://deploy@ftp.acme-shop.invalid:22              │                    
                    │  Remote   /var/www/vhosts/acme/httpdocs                  │                    
                    │  Changes  5 uploads (184.2 KB) · 2 remote deletes ARMED  │                    
                    │  Auth     macOS Keychain ✓                               │                    
                    │                                                          │                    
                    │  Uploads overwrite live files immediately (no shell      │                    
                    │  rollback). Type the hostname to unlock upload:          │                    
                    │                                                          │                    
                    │  Hostname: ftp.acme-shop.invalid                              │                    
                    │  > ftp.acme-shop.d█                                      │                    
                    │                                                          │                    
                    │  [ Cancel ]                  [ ↑ Upload & Delete (7) ]   │                    
                    ╰──────────────────────────────────────────────────────────╯                    
                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
────────────────────────────────────────────────────────────────────────────────────────────────────
 type exact hostname to unlock · enter submit (locked) · esc cancel                                 
```

*Notes on the LIVE modal:*
- `[ ↑ Upload & Delete (7) ]` stays `Faint` / disabled until the `textinput` matches `ftp.acme-shop.invalid` verbatim (case-insensitive hostname match, trimmed). Once matched, the border shifts from `Danger` to `Accent`, a `✓ Host matches` hint appears right of the input, and `enter` starts the transfer.
- If `0 deletes`, the button reads `[ ↑ Upload 5 files ]`.

#### Compact (`80×24`) — Review State (STAGING Target with Plaintext FTP Warning)

```text
 hoist push                                        acme-shop · main..HEAD (4)   
────────────────────────────────────────────────────────────────────────────────
┃ STAGING  ftp://dev@staging.acme-shop.invalid:21/httpdocs         ! FTP PLAINTEXT   
┃          profile: staging (.hoist/config.toml) · auth: Proton Pass ✓                 
────────────────────────────────────────────────────────────────────────────────
  UPLOAD  5/5 selected (184.2 KB)            [ ] Remote deletes (2 off)         
  ────────────────────────────────────────────────────────────────────────────  
  ▸ [✓] M  …/themes/acme/functions.php                                12.4 KB   
    [✓] M  …/themes/acme/header.php                                    4.1 KB   
    [✓] A  …/acme/assets/css/checkout.min.css                         48.7 KB   
    [✓] A  …/acme/assets/js/checkout.min.js                          116.8 KB   
    [✓] M  …/themes/acme/style.css                                     2.2 KB   
  EXCLUDED DELETES (press d to opt in)                                          
    [ ] D  …/acme/assets/css/legacy-cart.css                           delete   
    [ ] D  …/themes/acme/templates/old-banner.php                      delete   
                                                                                
                                                                                
                                                                                
                                                                                
                                                                                
                                                                                
┃ STAGING  5 files (184.2 KB) → staging.acme-shop.invalid  [ Cancel ]  [ ↑ Upload ]  
────────────────────────────────────────────────────────────────────────────────
 enter confirm · space toggle · d deletes · / filter · ? help · q quit          
```

*Note on STAGING confirmation:* Pressing `enter` focuses the inline confirmation dock at the bottom with **`[ Cancel ]` focused by default**; the user must press `→`/`tab` to focus `[ ↑ Upload ]` and press `enter` again.

---

### 3.2 Upload Progress Screen

#### Wide (`100×30`)

```text
 hoist  push · uploading                                        acme-shop · main..HEAD (4 commits)  
────────────────────────────────────────────────────────────────────────────────────────────────────
┃  LIVE   sftp://deploy@ftp.acme-shop.invalid:22/var/www/vhosts/acme/httpdocs                            
┃         profile: prod (.vscode/sftp.json)   auth: macOS Keychain ✓                                
────────────────────────────────────────────────────────────────────────────────────────────────────

  Uploading to ftp.acme-shop.invalid                                                      3 / 5 files    
  ██████████████████████████████████████████████████░░░░░░░░░░░░░░░░░░░░░░░░░  66%   121.4 / 184 KB 
  Speed: 89.2 KB/s · Elapsed: 00:02 · ETA: 00:01                                                    

  TRANSFER LOG                                                                                      
  ────────────────────────────────────────────────────────────────────────────────────────────────  
  ✓  ↑  wp-content/themes/acme/functions.php                              12.4 KB   0.2s   done     
  ✓  ↑  wp-content/themes/acme/header.php                                  4.1 KB   0.1s   done     
  ✓  ↑  wp-content/themes/acme/assets/css/checkout.min.css                48.7 KB   0.6s   done     
  ⠋  ↑  wp-content/themes/acme/assets/js/checkout.min.js        56.2 / 116.8 KB   [█████░░░░░] 48%  
  ○  ↑  wp-content/themes/acme/style.css                                   2.2 KB          queued   
  ○  ×  wp-content/themes/acme/assets/css/legacy-cart.css                                  queued   
  ○  ×  wp-content/themes/acme/templates/old-banner.php                                    queued   

                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
────────────────────────────────────────────────────────────────────────────────────────────────────
 ctrl+c abort after current file (2x to force)                                      uploading 3/5   
```

#### Compact (`80×24`)

```text
 hoist push · uploading                              acme-shop · main..HEAD     
────────────────────────────────────────────────────────────────────────────────
┃ LIVE  sftp://deploy@ftp.acme-shop.invalid:22/var/www/…/httpdocs                    
┃       profile: prod (.vscode/sftp.json) · auth: Keychain ✓                    
────────────────────────────────────────────────────────────────────────────────
  ██████████████████████████████████░░░░░░░░░░░░░░░░░░  66%   121 / 184 KB      
  3/5 files · 89 KB/s · elapsed 00:02 · eta 00:01                               
  ────────────────────────────────────────────────────────────────────────────  
  ✓ ↑ …/themes/acme/functions.php                              12.4 KB   0.2s   
  ✓ ↑ …/themes/acme/header.php                                  4.1 KB   0.1s   
  ✓ ↑ …/acme/assets/css/checkout.min.css                       48.7 KB   0.6s   
  ⠋ ↑ …/acme/assets/js/checkout.min.js                    56/117 KB       48%   
  ○ ↑ …/themes/acme/style.css                                   2.2 KB  queue   
  ○ × …/acme/assets/css/legacy-cart.css                                 queue   
  ○ × …/themes/acme/templates/old-banner.php                            queue   
                                                                                
                                                                                
                                                                                
                                                                                
                                                                                
                                                                                
                                                                                
────────────────────────────────────────────────────────────────────────────────
 ctrl+c abort after current file (2x force)                      uploading 3/5  
```

*Abort semantics:* Single `ctrl+c` transitions footer to `Aborting after current file finishes… (ctrl+c again to kill immediately)` so partially written remote files are avoided whenever possible.

---

### 3.3 Done & Error Summary Screens

#### Wide (`100×30`) — Clean Completion

```text
 hoist  push · complete                                         acme-shop · main..HEAD (4 commits)  
────────────────────────────────────────────────────────────────────────────────────────────────────
┃  LIVE   sftp://deploy@ftp.acme-shop.invalid:22/var/www/vhosts/acme/httpdocs                            
┃         profile: prod (.vscode/sftp.json)   auth: macOS Keychain ✓                                
────────────────────────────────────────────────────────────────────────────────────────────────────

┃ ✓  HOIST COMPLETE                                                                                 
┃    Uploaded 5 files (184.2 KB) · Deleted 2 remote files · 0 errors · 2.4s                         
┃    Target: sftp://deploy@ftp.acme-shop.invalid:22/var/www/vhosts/acme/httpdocs                         

  COMPLETED OPERATIONS                                                                              
  ────────────────────────────────────────────────────────────────────────────────────────────────  
  ✓  ↑  wp-content/themes/acme/functions.php                              12.4 KB   0.2s            
  ✓  ↑  wp-content/themes/acme/header.php                                  4.1 KB   0.1s            
  ✓  ↑  wp-content/themes/acme/assets/css/checkout.min.css                48.7 KB   0.6s            
  ✓  ↑  wp-content/themes/acme/assets/js/checkout.min.js                 116.8 KB   1.1s            
  ✓  ↑  wp-content/themes/acme/style.css                                   2.2 KB   0.1s            
  ✓  ×  wp-content/themes/acme/assets/css/legacy-cart.css                  remote   0.1s            
  ✓  ×  wp-content/themes/acme/templates/old-banner.php                    remote   0.2s            

                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
────────────────────────────────────────────────────────────────────────────────────────────────────
 enter / q exit · b browse remote · l toggle full log                                     exit: 0   
```

#### Wide (`100×30`) — Partial Failure / Error Summary

```text
 hoist  push · failed                                           acme-shop · main..HEAD (4 commits)  
────────────────────────────────────────────────────────────────────────────────────────────────────
┃  LIVE   sftp://deploy@ftp.acme-shop.invalid:22/var/www/vhosts/acme/httpdocs                            
┃         profile: prod (.vscode/sftp.json)   auth: macOS Keychain ✓                                
────────────────────────────────────────────────────────────────────────────────────────────────────

┃ ✗  PARTIAL FAILURE — 2 OF 7 OPERATIONS FAILED                                                     
┃    Uploaded 4 files · Deleted 1 file · Failed 2 · Skipped 0 · 3.1s                                
┃    Remote server is in a partial state. Press r to retry only the 2 failed items.                 

  FAILED ITEMS  (2)                                                                                 
  ────────────────────────────────────────────────────────────────────────────────────────────────  
  ▸ ✗  ↑  wp-content/themes/acme/assets/js/checkout.min.js                                116.8 KB  
          sftp: permission denied (SSH_FX_PERMISSION_DENIED)                                        
          remote: /var/www/vhosts/acme/httpdocs/wp-content/themes/acme/assets/js/checkout.min.js    

    ✗  ×  wp-content/themes/acme/templates/old-banner.php                                   delete  
          sftp: file locked or directory not writable                                               
          remote: /var/www/vhosts/acme/httpdocs/wp-content/themes/acme/templates/old-banner.php     

  SUCCEEDED  (5) — press l to expand                                                                
    ✓ 4 uploads, 1 delete completed cleanly                                                         

                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
                                                                                                    
────────────────────────────────────────────────────────────────────────────────────────────────────
 r retry 2 failed · l show succeeded · b browse remote · q exit                           exit: 1   
```

#### Compact (`80×24`) — Partial Failure / Error Summary

```text
 hoist push · failed                                 acme-shop · main..HEAD     
────────────────────────────────────────────────────────────────────────────────
┃ LIVE  sftp://deploy@ftp.acme-shop.invalid:22/var/www/…/httpdocs                    
┃       profile: prod (.vscode/sftp.json) · auth: Keychain ✓                    
────────────────────────────────────────────────────────────────────────────────
┃ ✗ PARTIAL FAILURE — 2 OF 7 FAILED                                             
┃   4 uploaded · 1 deleted · 2 failed · 3.1s                                    

  FAILED ITEMS (2)                                                              
  ────────────────────────────────────────────────────────────────────────────  
  ▸ ✗ ↑ …/acme/assets/js/checkout.min.js                             116.8 KB   
        sftp: permission denied (SSH_FX_PERMISSION_DENIED)                      
    ✗ × …/themes/acme/templates/old-banner.php                         delete   
        sftp: file locked or directory not writable                             

  SUCCEEDED (5) — press l to expand                                             
                                                                                
                                                                                
                                                                                
                                                                                
                                                                                
                                                                                
────────────────────────────────────────────────────────────────────────────────
 r retry 2 failed · l succeeded · b browse · q exit                    exit: 1  
```

---

### 3.4 Remote Browser (Tree + Preview)

#### Wide (`100×30`) — Two-Pane Split (Left 42 cols Tree, Right 57 cols Preview)

```text
 hoist  browse                                                  profile: prod · connected (42ms)    
────────────────────────────────────────────────────────────────────────────────────────────────────
┃  LIVE   sftp://deploy@ftp.acme-shop.invalid:22/var/www/vhosts/acme/httpdocs                            
┃         path: /wp-content/themes/acme/functions.php               auth: macOS Keychain ✓          
────────────────────────────────────────────────────────────────────────────────────────────────────
 REMOTE TREE  [focused]                   │ PREVIEW  functions.php                                  
 ─────────────────────────────────────────┼──────────────────────────────────────────────────────── 
 ▾ wp-content/                            │ 12.4 KB · -rw-r--r-- · 2026-12-10 09:38 · UTF-8         
   ▾ themes/                              │ ─────────────────────────────────────────────────────── 
     ▾ acme/                              │   1 │ <?php                                             
       ▸ assets/                    dir   │   2 │ /**                                               
       ▸ templates/                 dir   │   3 │  * Acme Storefront Theme                          
       ▸ functions.php          12.4 KB   │   4 │  */                                               
         header.php              4.1 KB   │   5 │                                                   
         footer.php              3.2 KB   │   6 │ declare(strict_types=1);                          
         style.css               2.2 KB   │   7 │                                                   
         theme.json              1.8 KB   │   8 │ add_action('wp_enqueue_scripts', function () {    
     ▸ twentytwentyfive/            dir   │   9 │     wp_enqueue_style(                             
   ▸ plugins/                       dir   │  10 │         'acme-checkout',                          
   ▸ uploads/                       dir   │  11 │         get_theme_file_uri('assets/css/checkout…  
   wp-config.php                 3.6 KB   │  12 │         [],                                       
   .htaccess                     1.1 KB   │  13 │         '2.4.1'                                   
   index.php                     0.4 KB   │  14 │     );                                            
                                          │  15 │ });                                               
                                          │  16 │                                                   
                                          │  17 │ function acme_format_price(int $cents): string {  
                                          │  18 │     return number_format($cents / 100, 2, ',', …  
                                          │  19 │ // … 286 more lines (scroll with tab + j/k)       
────────────────────────────────────────────────────────────────────────────────────────────────────
 j/k move · enter/l open · h collapse · tab preview · g download · / filter · R refresh · ? · q     
```

*Preview edge cases:*
- **Binary / image / archive files:** Preview pane shows metadata card (`image/png · 84.2 KB · 1200×800`) + first 8 lines of hex/ASCII header or `Binary file — press g to download locally`.
- **Large files (`> 512 KB`):** Preview fetches only the first 64 KB with an amber banner: `Showing first 64 KB of 14.2 MB — press g to download full file`.
- **Download action (`g`):** Opens a compact bottom bar `Download to: ./downloads/functions.php [enter save · esc cancel]` (pre-filled with current directory or matching local relative path; shows overwrite prompt if local file exists). Completed downloads show a 3-second inline status toast in the footer: `✓ Saved ./downloads/functions.php (12.4 KB)`.

#### Compact (`80×24`) — Single-Pane Mode (Tree View)

```text
 hoist browse                                    profile: prod · connected      
────────────────────────────────────────────────────────────────────────────────
┃ LIVE  sftp://deploy@ftp.acme-shop.invalid:22/var/www/…/httpdocs                    
┃       /wp-content/themes/acme/                           auth: Keychain ✓     
────────────────────────────────────────────────────────────────────────────────
 [Tree]  Preview                                                                
 ────────────────────────────────────────────────────────────────────────────── 
 ▾ wp-content/                                                          dir     
   ▾ themes/                                                            dir     
     ▾ acme/                                                            dir     
       ▸ assets/                                                        dir     
       ▸ templates/                                                     dir     
       ▸ functions.php                                12.4 KB   12-10 09:38     
         header.php                                    4.1 KB   12-10 09:38     
         footer.php                                    3.2 KB   12-02 14:11     
         style.css                                     2.2 KB   12-10 09:38     
         theme.json                                    1.8 KB   11-28 16:04     
     ▸ twentytwentyfive/                                                dir     
   ▸ plugins/                                                           dir     
   wp-config.php                                       3.6 KB   09-14 11:02     
   .htaccess                                           1.1 KB   10-01 08:45     
   index.php                                           0.4 KB   08-20 12:00     
────────────────────────────────────────────────────────────────────────────────
 j/k move · enter preview · g download · / filter · R refresh · ? help · q      
```

#### Compact (`80×24`) — Single-Pane Mode (Preview View, after pressing `enter` / `tab`)

```text
 hoist browse                                    profile: prod · connected      
────────────────────────────────────────────────────────────────────────────────
┃ LIVE  sftp://deploy@ftp.acme-shop.invalid:22/var/www/…/httpdocs                    
┃       /wp-content/themes/acme/functions.php              auth: Keychain ✓     
────────────────────────────────────────────────────────────────────────────────
  Tree  [Preview]   12.4 KB · -rw-r--r-- · 2026-12-10 09:38 · UTF-8             
 ────────────────────────────────────────────────────────────────────────────── 
   1 │ <?php                                                                    
   2 │ /**                                                                      
   3 │  * Acme Storefront Theme                                                 
   4 │  */                                                                      
   5 │                                                                          
   6 │ declare(strict_types=1);                                                 
   7 │                                                                          
   8 │ add_action('wp_enqueue_scripts', function () {                           
   9 │     wp_enqueue_style(                                                    
  10 │         'acme-checkout',                                                 
  11 │         get_theme_file_uri('assets/css/checkout.min.css'),               
  12 │         [],                                                              
  13 │         '2.4.1'                                                          
  14 │     );                                                                   
  15 │ });                                                                      
────────────────────────────────────────────────────────────────────────────────
 j/k scroll · pgup/pgdn page · g download · esc/h back to tree · q quit         
```

---

### 3.5 Credential Prompt

Triggered when no automatic credential source yields a secret (or after an authentication failure). Always shows **which server** is asking and **which stores were already checked**.

#### Wide (`100×30`)

```text
 hoist  auth                                                     acme-shop · profile: prod          
────────────────────────────────────────────────────────────────────────────────────────────────────
┃  LIVE   sftp://deploy@ftp.acme-shop.invalid:22/var/www/vhosts/acme/httpdocs                            
┃         profile: prod (.vscode/sftp.json)   auth: session prompt (required)                       
────────────────────────────────────────────────────────────────────────────────────────────────────
                                                                                                    
                                                                                                    
                   ╭────────────────────────────────────────────────────────────╮                   
                   │  Password Required                                         │                   
                   │                                                            │                   
                   │  Server   sftp://deploy@ftp.acme-shop.invalid:22                │                   
                   │  Profile  prod (.vscode/sftp.json)                         │                   
                   │                                                            │                   
                   │  Checked credential stores:                                │                   
                   │    · macOS Keychain      not found (service: hoist/prod)   │                   
                   │    · Proton Pass         pass-cli not configured           │                   
                   │    · Env $HOIST_PASSWORD unset                             │                   
                   │                                                            │                   
                   │  Password:                                                 │                   
                   │  > •••••••••••••••█                                        │                   
                   │                                                            │                   
                   │  [ ] Save to macOS Keychain after successful login         │                   
                   │      (leave unchecked to keep in memory for this run only) │                   
                   │                                                            │                   
                   │  [ Cancel ]                                [ Connect ]     │                   
                   ╰────────────────────────────────────────────────────────────╯                   
                                                                                                    
                                                                                                    
────────────────────────────────────────────────────────────────────────────────────────────────────
 enter connect · tab toggle save to keychain · esc cancel                                           
```

#### Compact (`80×24`)

```text
 hoist auth                                         acme-shop · profile: prod   
────────────────────────────────────────────────────────────────────────────────
┃ LIVE  sftp://deploy@ftp.acme-shop.invalid:22/var/www/…/httpdocs                    
┃       profile: prod (.vscode/sftp.json) · auth: session prompt                
────────────────────────────────────────────────────────────────────────────────
                                                                                
          ╭──────────────────────────────────────────────────────────╮          
          │  Password Required                                       │          
          │  Server: sftp://deploy@ftp.acme-shop.invalid:22               │          
          │                                                          │          
          │  Checked:                                                │          
          │   · Keychain: not found · Proton Pass: n/a · Env: unset  │          
          │                                                          │          
          │  Password:                                               │          
          │  > •••••••••••••••█                                      │          
          │                                                          │          
          │  [ ] Save to macOS Keychain (otherwise session-only)     │          
          │                                                          │          
          │  [ Cancel ]                               [ Connect ]    │          
          ╰──────────────────────────────────────────────────────────╯          
                                                                                
                                                                                
────────────────────────────────────────────────────────────────────────────────
 enter connect · tab save option · esc cancel                                   
```

*Security rules:*
- Uses `textinput.EchoPassword` with `•` (ASCII `*` in `HOIST_ASCII=1`).
- Never prints password length on auth failure; clears the input buffer immediately on error and displays an inline `✗ Authentication failed — check username/password` line inside the modal.
- Save-to-Keychain checkbox is rendered **only on macOS** (`runtime.GOOS == "darwin"`), unchecked by default, and only writes to Keychain *after* the remote login succeeds.

---

### 3.6 Plain Non-TTY Output (`NO_COLOR` / Piped / `--plain`)

Activated automatically when stdout is not a TTY, `TERM=dumb`, or `--plain` is passed. Never emits ANSI cursor movement, `\r` overwrites, spinners, or color codes when piped or under `NO_COLOR`.

#### `hoist status` (Non-TTY)

```text
hoist status
target:  LIVE  sftp://deploy@ftp.acme-shop.invalid:22/var/www/vhosts/acme/httpdocs
profile: prod (source: .vscode/sftp.json)
auth:    macOS Keychain (ready)
range:   main..HEAD (4 commits, merge-base a8f31c2)
notice:  2 uncommitted local files excluded from git diff

UPLOAD (5 files, 184.2 KB):
  M  wp-content/themes/acme/functions.php                       12.4 KB
  M  wp-content/themes/acme/header.php                           4.1 KB
  A  wp-content/themes/acme/assets/css/checkout.min.css         48.7 KB
  A  wp-content/themes/acme/assets/js/checkout.min.js          116.8 KB
  M  wp-content/themes/acme/style.css                            2.2 KB

REMOTE DELETES (2 files, excluded by default — pass --delete to include):
  D  wp-content/themes/acme/assets/css/legacy-cart.css
  D  wp-content/themes/acme/templates/old-banner.php
```

#### `hoist push` Without Confirmation Flags in Non-TTY Mode (Refuses Safely, Exit Code 2)

```text
hoist push (dry-run — non-interactive terminal)
target:  LIVE  sftp://deploy@ftp.acme-shop.invalid:22/var/www/vhosts/acme/httpdocs
profile: prod (source: .vscode/sftp.json)
auth:    macOS Keychain (ready)
plan:    5 uploads (184.2 KB), 0 remote deletes

ERROR: refusing to upload to LIVE target without interactive confirmation.
Re-run with:
  hoist push --confirm-host ftp.acme-shop.invalid
To also delete 2 removed remote files:
  hoist push --confirm-host ftp.acme-shop.invalid --delete
```

*(For non-production `staging`/`dev` profiles in non-TTY mode, `--yes` is sufficient; for `LIVE` profiles, `--confirm-host <exact-host>` is strictly required — `--yes` alone is rejected on LIVE.)*

#### `hoist push --confirm-host ftp.acme-shop.invalid --delete` (Non-TTY Execution)

```text
hoist push
target:  LIVE  sftp://deploy@ftp.acme-shop.invalid:22/var/www/vhosts/acme/httpdocs
profile: prod (source: .vscode/sftp.json)
auth:    macOS Keychain (ready)
plan:    5 uploads (184.2 KB), 2 remote deletes

[1/7] OK  UPLOAD  wp-content/themes/acme/functions.php (12.4 KB, 0.2s)
[2/7] OK  UPLOAD  wp-content/themes/acme/header.php (4.1 KB, 0.1s)
[3/7] OK  UPLOAD  wp-content/themes/acme/assets/css/checkout.min.css (48.7 KB, 0.6s)
[4/7] ERR UPLOAD  wp-content/themes/acme/assets/js/checkout.min.js — sftp: permission denied
[5/7] OK  UPLOAD  wp-content/themes/acme/style.css (2.2 KB, 0.1s)
[6/7] OK  DELETE  wp-content/themes/acme/assets/css/legacy-cart.css (0.1s)
[7/7] OK  DELETE  wp-content/themes/acme/templates/old-banner.php (0.1s)

SUMMARY: PARTIAL FAILURE — 4 uploaded, 2 deleted, 1 failed (1.2s)
FAILED:
  UPLOAD  wp-content/themes/acme/assets/js/checkout.min.js  (sftp: permission denied)
```

**Non-TTY Exit Codes** (aligned with `AGENTS.md` scaffold conventions):
- `0` — Success (or nothing to upload).
- `1` — Transfer, connection, or auth error (including partial failure).
- `2` — Config, git range, or missing confirmation flag error.
- `130` — User aborted (`SIGINT` / `esc`).

---

## 4. Interaction Model

### 4.1 Key Bindings

#### Global (All TUI Screens)

| Key | Action | Notes |
| :--- | :--- | :--- |
| `q` | Quit | Disabled while typing inside a `textinput` (filter / host confirm / password) |
| `ctrl+c` | Quit / Abort | During active upload: 1st press aborts gracefully after current file, 2nd forces exit |
| `esc` | Back / Cancel / Clear filter | Closes active modal or clears active filter before quitting |
| `?` | Toggle full help drawer | Opens `bubbles/help` expanded multi-column view above the footer |

#### Upload Review & Confirm (`hoist push`)

| Key | Action |
| :--- | :--- |
| `j` / `↓`, `k` / `↑` | Move cursor down / up |
| `g` / `G`, `pgup` / `pgdn` | Jump to top / bottom / page |
| `space` | Toggle current file on/off (works on uploads; on delete rows, arms deletes if needed) |
| `a` | Toggle all upload files (does NOT auto-arm remote deletes) |
| `d` | Explicit opt-in toggle for remote deletes (`off` ↔ `ARMED`; focuses delete section on first opt-in) |
| `u` | Toggle inclusion/inspection of uncommitted working-tree files (when dirty notice is shown) |
| `/` | Filter file list (inline `textinput` at top of list; `enter` keeps filter, `esc` clears) |
| `p` | Open profile switcher modal (when multiple profiles exist in `.hoist/config.toml` / `.vscode/sftp.json`) |
| `b` | Jump to Remote Browser for the currently targeted server |
| `enter` | Open confirmation gate (LIVE: host-input modal; STAGING: focus bottom `[ Cancel ] [ Upload ]` dock) |

#### Remote Browser (`hoist browse`)

| Key | Action |
| :--- | :--- |
| `j` / `↓`, `k` / `↑` | Move cursor in tree, or scroll lines in preview |
| `enter` / `l` / `→` | Expand folder, or load & focus file preview (switches to Preview tab on `< 96` cols) |
| `h` / `←` | Collapse folder / jump to parent folder, or return to Tree pane on `< 96` cols |
| `tab` | Switch focus between Tree and Preview panes |
| `g` | Download selected file (prompts for local target path; confirms before overwriting) |
| `/` | Filter visible tree entries |
| `R` | Refresh current directory listing from remote server |
| `e` | Edit the selected file (`hoist edit`): suspends the TUI, runs the editor and the plain review in the terminal, then reloads the entry |
| `p` | Switch server profile |
| `u` | Switch to Upload Review (`hoist push`) for current profile |

#### Edit Review (`hoist edit`)

The upload review with one row and the unified diff below it, under a `CHANGES` header.

| Key | Action |
| :--- | :--- |
| `j` / `k`, `pgup` / `pgdn` | Scroll the diff |
| `e` | Reopen the editor with the edited copy, then show the new diff |
| `enter` | Confirmation gate, as for push |

#### Backup Progress (`hoist backup`)

Listing shows a spinner with the files found so far. Copying shows the push progress bar by bytes, a line with files done, unchanged-and-linked, failed and open connections, and a log of the last files (`✓`, or `✗` with the error). The summary card is green for a complete snapshot and red for an incomplete one, followed by the errors. `ctrl+c` stops after the files in flight (the snapshot stays, marked incomplete); a second `ctrl+c` quits at once.

#### Summary Screen

| Key | Action |
| :--- | :--- |
| `r` | Retry failed items only (only active on partial/full failure; returns directly to Progress) |
| `l` | Toggle expanded log of succeeded operations |
| `b` | Open Remote Browser on target server |
| `enter` / `q` | Exit CLI |

### 4.2 Focus & Navigation Rules

- **Focus signaling:** Focused pane shows `BorderActive` (`Primary`) on its divider/header and `[focused]` (or `[Tree]` bold pill on narrow screens). Unfocused pane header drops to `Muted` + `Faint`.
- **Modal focus trap:** While any modal (`LiveHostConfirm`, `CredentialPrompt`, `ProfilePicker`, `DownloadPrompt`, `HostKeyVerify`, `HelpDrawer`) is open, all keys route exclusively to the modal. The underlying workspace remains visible but dimmed (`Faint`) — except the pinned Target Banner, which stays at full contrast so the user can always verify the server while typing.
- **No accidental confirm:** Default focus on non-LIVE confirmation dialogs is ALWAYS `[ Cancel ]`. Pressing `enter` twice rapidly never uploads unintentionally.

### 4.3 Help Bar & Full Keymap Drawer

- Powered by `bubbles/help` + `bubbles/key`.
- **Short view (default, 1 line):** Pinned at the bottom row, separated by a `─` hairline. Displays 5–7 highest-priority bindings for the active screen and active focus pane (`key` bold, `desc` muted, `·` subtle separator). Auto-truncates cleanly from the right when terminal width shrinks, always keeping `? help` and `q quit` (or `esc cancel` inside modals) visible.
- **Full view (`?` toggle):** Expands a 3-column grouped keybinding drawer (Navigation / Actions / Server) directly above the footer without covering the Target Banner.

### 4.4 Confirmation & Safety Gates

1. **LIVE Server Host-Name Gate (Default Safety Level)**
   - Any profile without explicit `env: staging` / `env: dev` / `safe: true` is treated as **`LIVE`** by default (safe-by-default for `.vscode/sftp.json`, which has no environment field!).
   - Pressing `enter` on Review opens the rounded `LIVE Confirm Production Upload` modal.
   - User must type the exact target hostname (e.g., `ftp.acme-shop.invalid`). Matching is case-insensitive and whitespace-trimmed; copy-paste is allowed.
   - Only when matched does the `[ ↑ Upload … ]` button enable and accept `enter`.
2. **STAGING / Dev Confirmation**
   - Uses an inline bottom confirmation dock with `[ Cancel ]` focused by default. User presses `tab`/`→` then `enter`.
3. **Remote Deletes Opt-In**
   - Files deleted in git (`D`) are listed in a visually separated `EXCLUDED REMOTE DELETES` group with `[ ]` unchecked by default.
   - Pressing `d` toggles remote deletes on, changes the delete banner/counter to `Danger` (`ARMED`), and adds the exact delete count to the confirmation prompt (`5 uploads · 2 remote deletes ARMED`).
   - Pressing `a` (select all uploads) never checks delete rows.
4. **Plaintext FTP Guard**
   - When `protocol` is plain `ftp`, the Target Banner displays `! FTP PLAINTEXT` in `Warning` colors.
   - Credentials and file contents travel unencrypted; the confirmation modal includes a single-line amber warning: `! Unencrypted FTP — password and files sent in plaintext`.
5. **FTPS Certificate / SFTP Host-Key Verification**
   - Unknown or changed SFTP host keys or invalid FTPS TLS certificates NEVER silently proceed.
   - Opens a rounded `Danger`/`Warning` modal displaying the server host, key algorithm, SHA-256 fingerprint, and whether it is **first-time (TOFU)** vs **CHANGED (possible MITM)**:
     - First-time: `[ Reject ]` (default) / `[ Trust & Save to known_hosts ]`
     - Changed key: `[ Abort ]` (default, strong `Danger` warning; requires explicit `--insecure-host-key` or manual `known_hosts` edit — no one-click bypass in TUI).

### 4.5 Error, Offline, Empty & Resize States

| State | Presentation | Recovery Actions |
| :--- | :--- | :--- |
| **Offline / DNS / Connection refused / Timeout** | Thick `Danger` left-bar card below Target Banner showing failed step (`dial tcp ftp.acme-shop.invalid:22: i/o timeout`), protocol, and timeout duration. | `r` retry connection · `p` switch profile · `q` quit |
| **Auth failed (cached store)** | Transitions directly to Credential Prompt modal with red banner: `✗ Login rejected by ftp.acme-shop.invalid (used macOS Keychain)` and empty password field. | Enter new password + `enter` · `esc` cancel |
| **Credential store error** (e.g., `pass-cli` locked) | Inline amber note in Credential Prompt explaining why store failed (`Proton Pass: vault locked — run 'pass-cli login' or enter password below`). | Enter session password · `esc` quit |
| **Empty git diff** | Clean centered/left-bar `Info` card below Target Banner: `Nothing to hoist — HEAD matches main (a8f31c2).` Lists uncommitted files count if any exist. | `u` include uncommitted · `b` browse remote · `q` quit |
| **Missing config** (no `.hoist/config.toml` and no `.vscode/sftp.json`) | Non-TUI friendly error printed to stderr (exit code `2`) with example `.hoist/config.toml` snippet and note that `.vscode/sftp.json` is auto-detected. | Create config or pass `--config <path>` |
| **Partial upload failure** | Summary screen with `Danger` card + expanded failed list with exact protocol error per file; failed items stay queued for retry. | `r` retry failed only · `l` inspect succeeded · `q` exit (`1`) |
| **Terminal too small (`< 60×18`)** | Clears canvas to minimal centered warning with current dimensions and minimum required (`60×18`). | Resize terminal (auto-recovers on `tea.WindowSizeMsg`) or `q` |

---

## 5. Component Inventory & Theme Package Spec

All colors, Lip Gloss styles, glyphs, and Bubbles styling helpers live in a single package: **`internal/ui/theme`**. No screen or view package should hardcode hex colors or raw ANSI escape codes.

### 5.1 Bubbles Component Mapping

| Hoist UI Element | Bubbles Package | Usage & Customization Notes |
| :--- | :--- | :--- |
| **File review list / Profile picker / Failed items** | `bubbles/list` (or custom delegate) | Use `bubbles/list` with a custom `ItemDelegate` for fixed-width columns (`▸ [✓]  M  dir/file   12.4 KB`), custom filtering (`/`), and zero-jitter cursor gutter. Disable default `list` title & status bar so hoist's pinned Target Banner and Footer remain authoritative. |
| **Remote browser tree** | `bubbles/list` (flat visible-node slice) | Represent expanded/collapsed tree as a flat slice of visible `treeNode` items rendered via custom `ItemDelegate` (indented `▾`/`▸` + name + right-aligned size/mtime). Keeps filtering, `j`/`k`, and scrolling consistent with review list. |
| **Remote file preview & Transfer log** | `bubbles/viewport` | `viewport.Model` with line-number gutter prepended when rendering text files; supports `j`/`k`, `pgup`/`pgdn`, mouse wheel, and scroll percentage in pane header. Transfer log auto-scrolls (`GotoBottom()`) during active uploads unless the user manually scrolls up. |
| **Overall & per-file upload progress** | `bubbles/progress` | Overall bar: `progress.New(progress.WithGradient(p.ProgressStart, p.ProgressEnd))` (`#38BDF8` → `#FB923C` on dark, `#0369A1` → `#C2410C` on light; solid `#`/`-` via `progress.WithSolidFill("")` in `NO_COLOR`). Active per-file mini-bar: 10-col `progress.Model` without percentage text duplication. |
| **Connecting / Transferring / Loading dir** | `bubbles/spinner` | `spinner.MiniDot` (Unicode) or `spinner.Line` (`-\|/`, `HOIST_ASCII=1`), styled with `Styles.Spinner` (`Primary`). |
| **Host confirmation, Password prompt, Filter, Download path** | `bubbles/textinput` | Styled via `theme.ApplyTextInput(&ti, opts)`. Password prompt sets `EchoMode = textinput.EchoPassword` and `EchoCharacter = glyphs.PasswordMask`. Host confirm sets `Placeholder = targetHost`. |
| **Bottom footer bar & `?` Help Drawer** | `bubbles/help` + `bubbles/key` | Every screen implements `help.KeyMap` (`ShortHelp()` + `FullHelp()`). Styled via `theme.ApplyHelp(&h)` so keycaps are `Bold` and descriptions are `Muted`. |

### 5.2 Theme Package Structure (`internal/ui/theme`)

```text
internal/ui/theme/
├── palette.go     // ColorScheme detection, NO_COLOR, Palette struct, Light/Dark hex values
├── glyphs.go      // Glyphs struct (Unicode vs ASCII fallback via HOIST_ASCII / locale)
├── styles.go      // Styles struct containing all Lip Gloss styles built from Palette
├── bubbles.go     // ApplyTextInput, ApplyProgress, ApplySpinner, ApplyHelp, ApplyViewport helpers
└── theme_test.go  // Dark, Light, NO_COLOR, and ASCII snapshot/invariant tests
```

#### Core Structs

```go
package theme

type Theme struct {
    Palette Palette
    Glyphs  Glyphs
    Styles  Styles
    NoColor bool
    ASCII   bool
    IsDark  bool
}

// Default builds a Theme from process env:
// NO_COLOR, HOIST_COLOR_SCHEME (auto|light|dark), HOIST_ASCII=1.
func Default() Theme
```

### 5.3 Lip Gloss Style Inventory (`theme.Styles`)

Every style name below maps 1-to-1 to a field on `theme.Styles`:

| Style Field | Lip Gloss Definition (Color Mode) | `NO_COLOR` Behavior |
| :--- | :--- | :--- |
| `AppBar` | `Background(Surface)`, `Foreground(OnSurface)`, `Padding(0, 1)` | Plain row + bottom `Divider` |
| `AppTitle` | `Foreground(Primary)`, `Bold(true)` | `Bold(true)` |
| `AppMeta` | `Foreground(Muted)` | `Faint(true)` |
| `TargetBannerLive` | `Border(ThickBorder(), false, false, false, true)`, `BorderForeground(Danger)`, `Background(SurfaceDanger)`, `Foreground(OnSurfaceDanger)`, `Padding(0, 1)` | Left `┃`, `Bold(true)` host, `[LIVE]` tag |
| `TargetBannerStaging` | `Border(ThickBorder(), false, false, false, true)`, `BorderForeground(Accent)`, `Background(Surface)`, `Foreground(OnSurface)`, `Padding(0, 1)` | Left `┃`, `[STAGING]` tag |
| `TargetHost` | `Bold(true)` (inherits banner fg) | `Bold(true)` |
| `TargetMeta` | `Foreground(Muted)` (on banner bg) | `Faint(true)` |
| `BadgeLive` | `Background(Danger)`, `Foreground(OnDanger)`, `Bold(true)`, `Padding(0, 1)` | `Reverse(true)`, `Bold(true)`, `Padding(0, 1)` |
| `BadgeStaging` | `Background(Accent)`, `Foreground(OnAccent)`, `Bold(true)`, `Padding(0, 1)` | `Reverse(true)`, `Padding(0, 1)` |
| `BadgePlaintext` | `Background(Warning)`, `Foreground(OnWarning)`, `Bold(true)`, `Padding(0, 1)` | `Bold(true)` with `[! FTP PLAINTEXT]` |
| `BadgeSuccess` | `Background(Success)`, `Foreground(OnSuccess)`, `Bold(true)`, `Padding(0, 1)` | `Reverse(true)`, `Bold(true)` |
| `BadgeError` | `Background(Danger)`, `Foreground(OnDanger)`, `Bold(true)`, `Padding(0, 1)` | `Reverse(true)`, `Bold(true)` |
| `NoticeWarning` | `Border(ThickBorder(), false, false, false, true)`, `BorderForeground(Warning)`, `Background(SurfaceWarning)`, `Foreground(OnSurfaceWarning)`, `Padding(0, 1)` | Left `┃`, `Bold(true)` prefix `!` |
| `NoticeInfo` | `Border(ThickBorder(), false, false, false, true)`, `BorderForeground(Info)`, `Padding(0, 1)` | Left `┃` |
| `CardSuccess` | `Border(ThickBorder(), false, false, false, true)`, `BorderForeground(Success)`, `Padding(0, 1)` | Left `┃`, `Bold(true)` heading |
| `CardError` | `Border(ThickBorder(), false, false, false, true)`, `BorderForeground(Danger)`, `Background(SurfaceDanger)`, `Foreground(OnSurfaceDanger)`, `Padding(0, 1)` | Left `┃`, `Bold(true)` heading |
| `SectionHeader` | `Foreground(Muted)`, `Bold(true)` | `Bold(true)` |
| `Divider` | `Foreground(Border)` | `Faint(true)` |
| `RowNormal` | default fg/bg, `Padding(0, 1)` | default |
| `RowSelected` | `Background(SurfaceRaised)`, `Foreground(OnSurface)`, `Bold(true)`, `Padding(0, 1)` | `Reverse(true)`, `Bold(true)`, `Padding(0, 1)` |
| `RowDisabled` | `Foreground(Subtle)`, `Faint(true)`, `Padding(0, 1)` | `Faint(true)` |
| `PathDir` | `Foreground(Muted)`, `Faint(true)` | `Faint(true)` |
| `PathBase` | default fg (`Bold(true)` when selected) | default (`Bold(true)` when selected) |
| `DiffAdd` | `Foreground(Success)`, `Bold(true)` | `Bold(true)` (`A`) |
| `DiffModify` | `Foreground(Warning)`, `Bold(true)` | `Bold(true)` (`M`) |
| `DiffDelete` | `Foreground(Danger)`, `Bold(true)` | `Bold(true)` (`D`) |
| `DiffRename` | `Foreground(Info)`, `Bold(true)` | `Bold(true)` (`R`) |
| `FileSize` | `Foreground(Muted)`, `Width(9)`, `Align(lipgloss.Right)` | `Faint(true)`, right-aligned |
| `PaneHeader` | `Foreground(Muted)`, `Bold(true)` | `Faint(true)` |
| `PaneHeaderFocused` | `Foreground(Primary)`, `Bold(true)` | `Bold(true)`, `Underline(true)` |
| `PaneDivider` | `Foreground(Border)` | `Faint(true)` |
| `LineNumber` | `Foreground(Subtle)`, `Width(4)`, `Align(lipgloss.Right)` | `Faint(true)` |
| `Modal` | `Border(RoundedBorder())`, `BorderForeground(BorderActive)`, `Background(Surface)`, `Foreground(OnSurface)`, `Padding(1, 2)` | `Border(RoundedBorder())`, `Padding(1, 2)` |
| `ModalDanger` | `Modal.BorderForeground(Danger)` | `Modal` + `Bold(true)` title |
| `ButtonPrimary` | `Background(Accent)`, `Foreground(OnAccent)`, `Bold(true)`, `Padding(0, 2)` | `Reverse(true)`, `Bold(true)`, `Padding(0, 2)` |
| `ButtonDanger` | `Background(Danger)`, `Foreground(OnDanger)`, `Bold(true)`, `Padding(0, 2)` | `Reverse(true)`, `Bold(true)`, `Padding(0, 2)` |
| `ButtonNeutral` | `Background(SurfaceRaised)`, `Foreground(OnSurface)`, `Padding(0, 2)` | `[ Label ]` plain |
| `ButtonDisabled` | `Foreground(Subtle)`, `Faint(true)`, `Padding(0, 2)` | `Faint(true)` |
| `Footer` | `Padding(0, 1)` (above: `Divider`) | plain |
| `FooterKey` | `Bold(true)` | `Bold(true)` |
| `FooterDesc` | `Foreground(Muted)` | `Faint(true)` |
| `Spinner` | `Foreground(Primary)` | plain |

### 5.4 Bubbles Style Appliers (`internal/ui/theme/bubbles.go`)

- `ApplyTextInput(t Theme, ti *textinput.Model)`: sets `Prompt = "> "`, `PromptStyle = Primary`, `TextStyle = default`, `PlaceholderStyle = Faint`, `Cursor.Style = Primary`.
- `ApplyProgress(t Theme, width int) progress.Model`: returns gradient `#38BDF8 → #FB923C` (dark) / `#0369A1 → #C2410C` (light), `progress.WithFillCharacters('█', '░')` (or `'#', '-'` when `t.ASCII`), and solid monochrome fill when `t.NoColor`.
- `ApplySpinner(t Theme) spinner.Model`: `spinner.MiniDot` (or `spinner.Line` when `t.ASCII`) with `Style = t.Styles.Spinner`.
- `ApplyHelp(t Theme) help.Model`: maps `ShortKey`/`FullKey` to `FooterKey`, `ShortDesc`/`FullDesc` to `FooterDesc`, `ShortSeparator` to `" " + t.Glyphs.Sep + " "` in `Subtle`.

### 5.5 Reconciliation with Existing `internal/term` Scaffold

The repository starts with `internal/term/colors.go` and `internal/term/output.go` (from `cli-template`). To keep one source of truth:

- Replace the placeholder teal constants in `internal/term/colors.go` with references to `internal/ui/theme` (or move plain non-TTY formatters into `internal/ui/plain` writing to `term.W`).
- Keep `term.W` (`io.Writer`) as the output sink for all plain/non-TTY output so tests stay deterministic and capture stdout without PTYs.
- Use `theme.Default()` for `NO_COLOR` detection (checking `os.LookupEnv("NO_COLOR")`, not just `!= ""`, per the `no-color.org` specification).
