package main

import (
	"flag"
	"fmt"
	"strings"
)

var texts = map[string]map[string]string{
	"en": {
		"ready": "Ready to be adopted", "pair_help": "Enter this code in the Screenherd panel, under Screens",
		"server": "Server: %s", "device": "Device: %s", "no_content": "No content assigned yet",
		"connecting": "Connecting to %s…", "loading": "Loading…", "reconnecting": "The stream stopped. Connecting again…",
		"downloading": "Downloading %d of %d…", "offline": "offline", "unsupported": "This player cannot show this kind of content",
		"no_browser": "No web browser was found on this device", "waiting_page": "Waiting for %s…",
		"empty_playlist": "The playlist is empty", "setup_flag": "Start the player with  -server ADDRESS",
		"setup_title": "Connect this screen", "setup_label": "Address of your Screenherd server", "setup_hint": "For example 192.168.1.10:8088 or tv.example.com",
		"setup_go": "Connect", "setup_bad": "That is not an address.", "setup_none": "No Screenherd server answers at that address.",
		"setup_done":      "Connected. This window closes by itself.",
		"turned_rejected": "The server at %s did not accept this screen. Enter a server's address to try again.",
		"turned_blocked":  "The server at %s has blocked this screen. Its administrator can unblock it; until then, use another server.",
		"running_already": "Screenherd player is running already. To end it, press Alt+F4 in its window, or start it with -stop.",
		"bad_server":      "This is not a server address: %s",
		"no_mpv_windows":  "Screenherd player needs mpv to show video, and mpv.exe was not found.\n\nDownload mpv for Windows from https://mpv.io/installation/ , unpack it, and put mpv.exe next to this program (or in a folder named mpv beside it). Then start the player again.",
		"no_mpv_linux":    "Screenherd player needs mpv to show video, and mpv was not found. Install it with your package manager, for example: sudo apt install mpv",
		"mpv_broken":      "mpv was found at %s but does not start: %v",
	},
	"id": {
		"ready": "Siap diadopsi", "pair_help": "Masukkan kode ini di panel Screenherd, menu Layar",
		"server": "Server: %s", "device": "Perangkat: %s", "no_content": "Belum ada konten yang ditugaskan",
		"connecting": "Menghubungkan ke %s…", "loading": "Memuat…", "reconnecting": "Siaran terhenti. Menyambung lagi…",
		"downloading": "Mengunduh %d dari %d…", "offline": "luring", "unsupported": "Player ini tidak bisa menampilkan jenis konten ini",
		"no_browser": "Tidak ada browser web di perangkat ini", "waiting_page": "Menunggu %s…",
		"empty_playlist": "Playlist kosong", "setup_flag": "Jalankan player dengan  -server ALAMAT",
		"setup_title": "Hubungkan layar ini", "setup_label": "Alamat server Screenherd Anda", "setup_hint": "Misalnya 192.168.1.10:8088 atau tv.contoh.com",
		"setup_go": "Hubungkan", "setup_bad": "Itu bukan alamat.", "setup_none": "Tidak ada server Screenherd yang menjawab di alamat itu.",
		"setup_done":      "Terhubung. Jendela ini menutup sendiri.",
		"turned_rejected": "Server di %s tidak menerima layar ini. Isi alamat server untuk mencoba lagi.",
		"turned_blocked":  "Server di %s memblokir layar ini. Admin server itu bisa membuka blokirnya; sampai saat itu, pakai server lain.",
		"running_already": "Screenherd player sudah berjalan. Untuk menghentikannya, tekan Alt+F4 di jendelanya, atau jalankan dengan -stop.",
		"bad_server":      "Ini bukan alamat server: %s",
		"no_mpv_windows":  "Screenherd player memerlukan mpv untuk menampilkan video, dan mpv.exe tidak ditemukan.\n\nUnduh mpv untuk Windows dari https://mpv.io/installation/ , ekstrak, lalu letakkan mpv.exe di samping program ini (atau di folder bernama mpv di sebelahnya). Setelah itu jalankan lagi player ini.",
		"no_mpv_linux":    "Screenherd player memerlukan mpv untuk menampilkan video, dan mpv tidak ditemukan. Pasang lewat pengelola paket, misalnya: sudo apt install mpv",
		"mpv_broken":      "mpv ditemukan di %s tetapi tidak bisa dijalankan: %v",
	},
}

// pickLang chooses the language of the texts on screen.
func pickLang(given string) string {
	l := strings.ToLower(given)
	if l == "" {
		l = strings.ToLower(systemLang())
	}
	if strings.HasPrefix(l, "id") || strings.HasPrefix(l, "in_") {
		return "id"
	}
	return "en"
}

func (p *Player) t(key string, args ...any) string { return tr(p.lang, key, args...) }

// tr is a text in the given language, English where that has none.
func tr(lang, key string, args ...any) string {
	s, ok := texts[lang][key]
	if !ok {
		s = texts["en"][key]
	}
	if len(args) > 0 {
		return fmt.Sprintf(s, args...)
	}
	return s
}

// startArgs are the options the player was started with that a later start
// at sign-in has to repeat.
func startArgs(flags *flag.FlagSet) (out []string) {
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "autostart", "reset", "version", "windowed", "stop":
		case "data": // a portable player finds its folder itself, wherever it was carried to
			if d := f.Value.String(); d != defaultData() {
				out = append(out, "-data="+d)
			}
		case "mpv-arg":
			if m, ok := f.Value.(*multiFlag); ok {
				for _, v := range *m {
					out = append(out, "-mpv-arg="+v)
				}
			}
		default:
			out = append(out, "-"+f.Name+"="+f.Value.String())
		}
	})
	return
}
