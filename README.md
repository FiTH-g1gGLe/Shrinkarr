<p align="center"><img src="docs/shrinkarr-logo.svg" width="420" alt="Shrinkarr"></p>

<h3 align="center">Same show, less space.</h3>

<p align="center">Shrinkarr makes big films and TV smaller while keeping them looking good.<br>It works alongside <b>Plex</b>, <b>Radarr</b> and <b>Sonarr</b>, on Windows, with no Docker.</p>

<p align="center"><img src="docs/screenshots/queue.png" width="860" alt="A film waiting for an OK, with its new size and picture scores"></p>

## Install on Windows

1. Download **[Shrinkarr-Windows.zip](https://github.com/FiTH-g1gGLe/Shrinkarr/releases/latest/download/Shrinkarr-Windows.zip)** and unzip **all** of it. FFmpeg is in there too.
2. Double-click `shrinkarr.exe`. Your browser opens the setup wizard at `http://localhost:5160`.
3. Afterwards, turn on **Settings → General → Run in the background**.

## What happens to a file

| Step | |
| --- | --- |
| **Look** | Reads every file and says what it would do, and why. Good files are left alone. |
| **Test** | Converts short samples and scores them. Picks the smallest version that passes for picture, worst moments and fine detail. If nothing passes, the file is left alone. |
| **Convert** | Makes a new H.265 file in a separate folder. The best English sound, English subtitles, chapters and fonts are copied untouched; other languages, commentary and audio description are dropped. A Dolby Digital Plus track is added if there isn't one that suits TV speakers. |
| **Check** | Plays the whole new file through, compares its length, frames and tracks, then scores its picture against the original in up to 8 places. If any part falls short it tries once more with better settings, or leaves the file alone. |
| **Your OK** | Shows before and after, as pictures and as short clips. You can OK them all at once, or turn this off later. Files that only lost tracks go straight in. |
| **Swap** | Moves the original into a holding folder and the new file into its place, then tells Radarr or Sonarr and Plex. |
| **Clear up** | Deletes the original once Radarr or Sonarr and Plex have all seen the new file. Turn this off to keep originals for 14 days with an Undo button. Foreign films that lose their own language are always kept that long. |

Files that don't need shrinking still get their extra tracks removed. The picture and the sound that stays are copied bit for bit, and that's checked.

**No English sound?** The original sound stays, with English subtitles switched on. If the title is an English one, Shrinkarr asks Radarr or Sonarr to look for another copy. **No English subtitles?** It asks Plex to download some.

It pauses while Plex is converting for someone or SABnzbd is unpacking, and never swaps a file that's being watched.

**4K, HDR, Dolby Vision, interlaced, HEVC and AV1 files are never converted.**

## Re-download protection

TRaSH's usual rules score 1080p x265 at -10000, so Radarr could decide a converted file is bad and download it again. Shrinkarr adds one custom format, **Shrinkarr (converted)**, that only matches its own files. If a Recyclarr sync resets the score, Shrinkarr puts it back within five minutes. To stop the reset happening at all, add the name to Recyclarr's exceptions:

```yaml
reset_unmatched_scores:
  enabled: true
  except:
    - Shrinkarr (converted)
```

## Where things are

- Settings and log: `C:\ProgramData\Shrinkarr`
- Held originals: a `Shrinkarr\Held` folder on the same drive as your library. Use History to put one back rather than moving files by hand.

<details><summary><b>For developers</b></summary>

```sh
go build -o shrinkarr ./cmd/shrinkarr
SHRINKARR_FFMPEG=/folder/with/ffmpeg go test ./...   # needs an FFmpeg with libvmaf and libx265
```

| Folder | |
| --- | --- |
| `internal/media` | Reading, testing, converting and checking files |
| `internal/app` | Scan, queue, swap, undo, crash recovery, web API |
| `internal/arr`, `plex`, `sab`, `notify` | The other apps |
| `internal/store` | Settings, jobs and library files |
| `internal/web` | The web interface, sharing [Encorr](https://github.com/FiTH-g1gGLe/Encorr)'s design |

</details>

MIT © 2026 g1gGLe. The download includes [FFmpeg](https://ffmpeg.org) (GPL v3, builds by [BtbN](https://github.com/BtbN/FFmpeg-Builds)). Plex, Radarr, Sonarr, SABnzbd and Discord logos belong to their owners.
