package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

// Exercise the production bindings and profile manager through the browser.
// Native window operations are recorded and Facebook navigation is stubbed;
// no real accounts or external requests are used.
func TestAccountWorkspacesUI(t *testing.T) {
	testAccountWorkspacesUI(t, false)
}

func TestFacebookPageFetchDialogUI(t *testing.T) {
	testAccountWorkspacesUI(t, true)
}

func TestThemePickerBrowsingUI(t *testing.T) {
	testAccountWorkspacesUI(t, false, "themes")
}

func TestMarketplaceWindowUI(t *testing.T) {
	testAccountWorkspacesUI(t, false, "marketplace")
}

func TestMarketplacePublishUI(t *testing.T) {
	testAccountWorkspacesUI(t, false, "marketplace-publish")
}

func TestMarketplaceToursUI(t *testing.T) {
	testAccountWorkspacesUI(t, false, "marketplace-tours")
}

func TestHouseLocationEditingUI(t *testing.T) {
	testAccountWorkspacesUI(t, false, "house-location")
}

func testAccountWorkspacesUI(t *testing.T, pageFetchOnly bool, viewOnly ...string) {
	t.Helper()
	if !*browserIntegration {
		t.Skip("enable with -browser-integration; build frontend first")
	}
	paletteData, err := os.ReadFile("frontend/src/lib/theme-palettes.json")
	if err != nil {
		t.Fatal(err)
	}
	var themePalettes []json.RawMessage
	if err := json.Unmarshal(paletteData, &themePalettes); err != nil {
		t.Fatal(err)
	}
	themeCount := len(themePalettes) + 2
	chrome, found := launcher.LookPath()
	if !found {
		t.Fatal("Chrome required")
	}
	m, err := newProfileService(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// UI fixtures never read or write the real operating-system credential store.
	m.loginVault = &profileLoginVault{root: m.root, key: make([]byte, 32)}
	defer m.ServiceShutdown()
	business, err := m.CreateProfile("Business")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ id, user, group string }{{"default", "personal-user", "Personal group"}, {business.ID, "business-user", "Business group"}} {
		s, _ := m.session(entry.id)
		if err := s.saveGroups(entry.user, []Group{{ID: entry.user, Name: entry.group}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.SelectProfile("default"); err != nil {
		t.Fatal(err)
	}
	methods := map[uint32]reflect.Value{}
	bound := reflect.ValueOf(m)
	for i := 0; i < bound.NumMethod(); i++ {
		name := bound.Type().Method(i).Name
		hash := fnv.New32a()
		_, _ = hash.Write([]byte("main.ProfileService." + name))
		methods[hash.Sum32()] = bound.Method(i)
	}
	var maximised, minimised, closed atomic.Bool
	var createListingOpens atomic.Int64
	var marketplacePublishes atomic.Int64
	createListingMethod := fnv.New32a()
	_, _ = createListingMethod.Write([]byte("main.ProfileService.OpenCreateListing"))
	var locationOpens atomic.Int64
	var locationProfile atomic.Value
	var failLocationOpen atomic.Bool
	var locationState atomic.Value
	locationState.Store("idle")
	var locationRun atomic.Uint64
	var locationCancels atomic.Int64
	var locationSearchCalls atomic.Int64
	locationSearchMethod := fnv.New32a()
	_, _ = locationSearchMethod.Write([]byte("main.ProfileService.SearchMarketplaceLocations"))

	locationStatusMethod, locationCancelMethod := fnv.New32a(), fnv.New32a()
	_, _ = locationStatusMethod.Write([]byte("main.ProfileService.GetMarketplaceLocationStatus"))
	_, _ = locationCancelMethod.Write([]byte("main.ProfileService.CancelMarketplaceLocation"))

	locationMethod := fnv.New32a()
	_, _ = locationMethod.Write([]byte("main.ProfileService.OpenMarketplaceLocation"))
	var auxiliaryProfile atomic.Value
	var nativeTitles, windowActions sync.Map
	var copiedLogProfile atomic.Value
	var uploadedImages atomic.Value
	var pageFetches sync.Map
	var pageFetchStarts atomic.Int64
	var fakeGroupsOpened, fakeGroupsLoading atomic.Bool
	var postedFacebookCards, scheduledFacebookCards atomic.Value
	var stoppedFacebookPost atomic.Bool
	var stallConnectivity atomic.Bool
	connectivityStarted := make(chan struct{})
	connectivityRelease := make(chan struct{})
	var releaseConnectivity sync.Once
	files := http.FileServer(http.Dir("frontend/dist"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/wails/runtime" {
			files.ServeHTTP(w, r)
			return
		}
		var call struct {
			Object int `json:"object"`
			Method int `json:"method"`
			Args   struct {
				MethodID uint32            `json:"methodID"`
				Args     []json.RawMessage `json:"args"`
				Title    string            `json:"title"`
			} `json:"args"`
		}
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if len(viewOnly) > 0 && viewOnly[0] == "marketplace-publish" && call.Args.MethodID == 4270654621 {
			var id string
			var media MarketplaceTestMedia
			if len(call.Args.Args) != 2 || json.Unmarshal(call.Args.Args[0], &id) != nil || json.Unmarshal(call.Args.Args[1], &media) != nil || id != "default" || len(media.Photos) != 1 {
				t.Error("Publish did not receive the selected account and saved media")
			}
			n := marketplacePublishes.Add(1)
			if (n == 1 && media.Fields == nil) || (n == 2 && media.VehicleFields == nil) || (n >= 3 && media.HomeFields == nil) {
				t.Error("Publish used the wrong listing payload")
			}
			result := MarketplacePublishResult{State: "submitted"}
			if n == 2 {
				result.State = "unknown"
			}
			if n == 3 {
				result.State, result.Message = "failed", "Fixture preparation failed"
			}
			_ = json.NewEncoder(w).Encode(result)
			return
		}
		if call.Args.MethodID == createListingMethod.Sum32() {
			createListingOpens.Add(1)
			_ = json.NewEncoder(w).Encode(nil)
			return
		}
		if call.Args.MethodID == locationSearchMethod.Sum32() {
			var id, query string
			var address bool
			_ = json.Unmarshal(call.Args.Args[0], &id)
			_ = json.Unmarshal(call.Args.Args[1], &query)
			if len(call.Args.Args) > 2 {
				_ = json.Unmarshal(call.Args.Args[2], &address)
			}
			if id != "default" {
				t.Error("location search used the wrong account")
			}
			locationSearchCalls.Add(1)
			if query == "Old" {
				time.Sleep(700 * time.Millisecond)
			}
			hits := []MarketplaceLocationHit{}
			if query != "zzzz" {
				label := "Nairobi, Kenya"
				if query == "Old" {
					label = "Old City"
				}
				if strings.TrimSpace(query) == "langley" {
					label = "Langley, BC, Canada"
					if address && len(viewOnly) > 0 && viewOnly[0] == "house-location" && query != "langley " {
						t.Error("House query whitespace was removed before search")
					}
				}
				kind := "PLACE_TYPEAHEAD"
				if address {
					kind = "STREET_PLACE_TYPEAHEAD"
				}
				hits = append(hits, MarketplaceLocationHit{PageID: "114751268540391", Label: label, Subtitle: "City", Latitude: -1.28333, Longitude: 36.8167, City: "Nairobi", SearchType: kind, SearchQuery: query})
				if address && query == "nairobi" {
					body, readErr := os.ReadFile("testdata/marketplace/home-geocoded-addresses.json")
					if readErr != nil {
						t.Error(readErr)
					}
					parsed, parseErr := parseMarketplaceLocations(body, true)
					if parseErr != nil {
						t.Error(parseErr)
					}
					hits = parsed
					for i := range hits {
						hits[i].SearchType = kind
						hits[i].SearchQuery = query
					}
				}
			}
			_ = json.NewEncoder(w).Encode(hits)
			return
		}
		if call.Args.MethodID == locationStatusMethod.Sum32() {
			var id string
			var address bool
			_ = json.Unmarshal(call.Args.Args[0], &id)
			if len(call.Args.Args) > 1 {
				_ = json.Unmarshal(call.Args.Args[1], &address)
			}
			status := MarketplaceLocationStatus{State: "idle", Address: address}
			if locationProfile.Load() == id {
				status.RunID, status.State = locationRun.Load(), locationState.Load().(string)
				status.Captured = status.State == "ready"
			}
			_ = json.NewEncoder(w).Encode(status)
			return
		}
		if call.Args.MethodID == locationCancelMethod.Sum32() {
			locationCancels.Add(1)
			locationState.Store("cancelled")
			_ = json.NewEncoder(w).Encode(nil)
			return
		}
		if call.Args.MethodID == locationMethod.Sum32() {
			var id string
			var query string
			if len(call.Args.Args) != 3 || json.Unmarshal(call.Args.Args[0], &id) != nil || json.Unmarshal(call.Args.Args[1], &query) != nil || strings.TrimSpace(query) == "" {
				t.Error("location browser did not receive an account and initial query")
			}
			locationProfile.Store(id)
			locationOpens.Add(1)
			if failLocationOpen.Swap(false) {
				w.WriteHeader(500)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "Could not open the link. Please try again."})
				return
			}
			locationRun.Add(1)
			locationState.Store("waiting_login")
			_ = json.NewEncoder(w).Encode(nil)
			return
		}
		if call.Object == 10 {
			_ = json.NewEncoder(w).Encode(nil)
			return
		}
		if pageFetchOnly && call.Args.MethodID == 4101159777 && stallConnectivity.CompareAndSwap(true, false) {
			close(connectivityStarted)
			select {
			case <-connectivityRelease:
			case <-r.Context().Done():
				return
			}
			_ = json.NewEncoder(w).Encode(ConnectivityStatus{Known: true, Online: false})
			return
		}

		if call.Args.MethodID == 3662562897 || call.Args.MethodID == 3704090331 || call.Args.MethodID == 714486655 {
			var id string
			_ = json.Unmarshal(call.Args.Args[0], &id)
			status := FacebookPageFetchStatus{State: "idle", Posts: []FacebookPagePost{}}
			if saved, ok := pageFetches.Load(id); ok {
				status = saved.(FacebookPageFetchStatus)
			}
			switch call.Args.MethodID {
			case 3662562897:
				var target string
				var count int
				_ = json.Unmarshal(call.Args.Args[1], &target)
				_ = json.Unmarshal(call.Args.Args[2], &count)
				if id != "default" || target != "https://web.facebook.com/swiftlineMotors" || count != 2 {
					t.Errorf("unexpected fetch account/options: %s %s %d", id, target, count)
				}
				status = FacebookPageFetchStatus{RunID: uint64(pageFetchStarts.Add(1)), State: "logged_out", Target: count, Message: "Finish signing in in Chrome. Postika will continue automatically.", Posts: []FacebookPagePost{}}
				pageFetches.Store(id, status)
			case 714486655:
				var runID uint64
				_ = json.Unmarshal(call.Args.Args[1], &runID)
				if runID != status.RunID {
					t.Error("cancelled the wrong page fetch")
				}
				status.State = "cancelled"
				pageFetches.Store(id, status)
				_ = json.NewEncoder(w).Encode(nil)
				return
			}
			_ = json.NewEncoder(w).Encode(status)
			return
		}
		if call.Object == 6 {
			windowActions.Store(fmt.Sprintf("%s#%d", r.Referer(), call.Method), true)
			var result any
			switch call.Method {
			case 5:
				// Focus the native window after Marketplace setup.
			case 14:
				result = maximised.Load()
			case 17:
				minimised.Store(true)
			case 39:
				maximised.Store(!maximised.Load())
			case 2:
				closed.Store(true)
			case 34:
				nativeTitles.Store(r.Referer(), call.Args.Title)
			default:
				t.Errorf("unexpected window action: %d", call.Method)
			}
			_ = json.NewEncoder(w).Encode(result)
			return
		}
		if call.Args.MethodID == 710182265 || call.Args.MethodID == 1194434161 {
			var id string
			if len(call.Args.Args) != 1 || json.Unmarshal(call.Args.Args[0], &id) != nil {
				t.Error("missing account for auxiliary window")
			}
			auxiliaryProfile.Store(id)
			_ = json.NewEncoder(w).Encode(nil)
			return
		}
		if call.Args.MethodID == 558896662 {
			var id string
			_ = json.Unmarshal(call.Args.Args[0], &id)
			copiedLogProfile.Store(id)
			_ = json.NewEncoder(w).Encode(nil)
			return
		}
		if pageFetchOnly {
			switch call.Args.MethodID {
			case 3411990957:
				fakeGroupsOpened.Store(true)
				fakeGroupsLoading.Store(true)
				_ = json.NewEncoder(w).Encode(nil)
				return
			case 2512580126:
				_ = json.NewEncoder(w).Encode("session_captured")
				return
			case 4280265894:
				if fakeGroupsOpened.Load() {
					state := "complete"
					if fakeGroupsLoading.Load() {
						state = "loading"
					}
					_ = json.NewEncoder(w).Encode(GroupsLoadStatus{State: state, Message: "Loaded 2 groups…", Groups: []Group{{ID: "personal-user", Name: "Personal group"}, {ID: "second-group", Name: "Second group"}}})
					return
				}
			case 3098564704, 1560895530:
				var profileID string
				var selected []string
				var posts []FacebookPagePost
				_ = json.Unmarshal(call.Args.Args[0], &profileID)
				_ = json.Unmarshal(call.Args.Args[1], &selected)
				_ = json.Unmarshal(call.Args.Args[2], &posts)
				if profileID != "default" || len(selected) != 2 || len(posts) != 2 || posts[0].Text != "First fetched post" || len(posts[0].Images) != 2 || posts[1].Text != "Second fetched post" || len(posts[1].Images) != 0 {
					t.Error("fetched cards or selected groups were lost before posting")
				}
				if call.Args.MethodID == 3098564704 {
					postedFacebookCards.Store(posts)
				} else {
					var at string
					_ = json.Unmarshal(call.Args.Args[4], &at)
					if _, err := parsePostingSchedule(at, time.Now()); err != nil {
						t.Error(err)
					}
					scheduledFacebookCards.Store(posts)
				}
				if stoppedFacebookPost.Load() {
					_ = json.NewEncoder(w).Encode(PostingStatus{State: "stopped", Message: "Posting stopped."})
					return
				}
				_ = json.NewEncoder(w).Encode(PostingStatus{State: "complete", Message: "Posting finished."})
				return
			}
		}
		if call.Args.MethodID == 2067197279 {
			var uploads []PostUpload
			if err := json.Unmarshal(call.Args.Args[4], &uploads); err != nil {
				t.Error(err)
			}
			uploadedImages.Store(uploads)
			_ = json.NewEncoder(w).Encode(PostingStatus{State: "complete", Message: "Posting finished."})
			return
		}
		if call.Args.MethodID == 3411990957 {
			_ = json.NewEncoder(w).Encode(nil)
			return
		}
		method, ok := methods[call.Args.MethodID]
		if !ok {
			http.Error(w, "unknown method", 400)
			return
		}
		args := []reflect.Value{}
		position := 0
		for i := 0; i < method.Type().NumIn(); i++ {
			typ := method.Type().In(i)
			if typ == reflect.TypeOf((*context.Context)(nil)).Elem() {
				args = append(args, reflect.ValueOf(r.Context()))
				continue
			}
			value := reflect.New(typ)
			if position >= len(call.Args.Args) || json.Unmarshal(call.Args.Args[position], value.Interface()) != nil {
				http.Error(w, "invalid args", 400)
				return
			}
			args = append(args, value.Elem())
			position++
		}
		var result any
		for _, value := range method.Call(args) {
			if value.Type().Implements(reflect.TypeOf((*error)(nil)).Elem()) {
				if !value.IsNil() {
					w.WriteHeader(500)
					_ = json.NewEncoder(w).Encode(map[string]string{"message": value.Interface().(error).Error()})
					return
				}
			} else {
				result = value.Interface()
			}
		}
		_ = json.NewEncoder(w).Encode(result)
	}))
	defer server.Close()
	defer releaseConnectivity.Do(func() { close(connectivityRelease) })
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	launch := launcher.New().Bin(chrome).UserDataDir(t.TempDir()).Headless(true)
	control, err := launch.Launch()
	if err != nil {
		t.Fatal(err)
	}
	browser := rod.New().ControlURL(control).Context(ctx).NoDefaultDevice()
	if err := browser.Connect(); err != nil {
		launch.Kill()
		t.Fatal(err)
	}
	defer func() { _ = browser.Context(context.Background()).Close(); time.Sleep(500 * time.Millisecond) }()
	page, err := browser.Page(proto.TargetCreateTarget{URL: "about:blank"})
	if err != nil {
		t.Fatal(err)
	}
	// This fixture exercises existing-user workflows. Keep the first-run tour
	// invitation from taking focus during cross-window checks.
	page.MustEvalOnNewDocument(`['postika:guided-tour:v1','postika:guided-tour:marketplace:v1','postika:guided-tour:listing-types:v1','postika:guided-tour:listing-editor:v1'].forEach(key=>localStorage.setItem(key,'seen'))`)
	if err := page.Navigate(server.URL); err != nil {
		t.Fatal(err)
	}
	if err := page.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: 1200, Height: 800, DeviceScaleFactor: 1}); err != nil {
		t.Fatal(err)
	}
	awaitPage := func(target *rod.Page, predicate string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			result, err := target.Eval(predicate)
			if err == nil && result.Value.Bool() {
				return
			}
			select {
			case <-ctx.Done():
				snapshot, _ := target.Context(context.Background()).Timeout(time.Second).Eval(`() => ({text:document.body.innerText.slice(0,2000),featureScroll:document.querySelector('#features-content')?.scrollTop,active:document.activeElement?.outerHTML.slice(0,250),account:{disabled:document.querySelector('#account-profile')?.disabled,expanded:document.querySelector('#account-profile')?.getAttribute('aria-expanded'),menuDisabled:document.querySelector('.menu-controls')?.disabled},inputs:[...document.querySelectorAll('input')].map(i=>({type:i.type,disabled:i.disabled,validation:i.validationMessage})),errors:[...document.querySelectorAll('.error')].map(e=>e.textContent)})`)
				t.Fatalf("UI timed out: %s (%v), snapshot: %v", predicate, err, snapshot)
			case <-time.After(25 * time.Millisecond):
				if time.Now().After(deadline) {
					snapshot, _ := target.Context(context.Background()).Timeout(time.Second).Eval(`() => ({text:document.body.innerText.slice(0,2000),featureScroll:document.querySelector('#features-content')?.scrollTop,active:document.activeElement?.outerHTML.slice(0,250),account:{disabled:document.querySelector('#account-profile')?.disabled,expanded:document.querySelector('#account-profile')?.getAttribute('aria-expanded'),menuDisabled:document.querySelector('.menu-controls')?.disabled},inputs:[...document.querySelectorAll('input')].map(i=>({type:i.type,disabled:i.disabled,validation:i.validationMessage}))})`)
					t.Fatalf("UI did not settle: %s, snapshot: %v", predicate, snapshot)
				}
			}
		}
	}
	await := func(predicate string) { t.Helper(); awaitPage(page, predicate) }
	chooseTheme := func(target *rod.Page, id string) {
		t.Helper()
		target.MustActivate()
		target.MustElement("[data-theme-picker]").MustClick()
		awaitPage(target, fmt.Sprintf(`() => document.querySelector('dialog[aria-labelledby="theme-picker-heading"]')?.open && document.querySelectorAll('#theme-options [data-theme-id]').length===%d`, themeCount))
		target.MustElement(fmt.Sprintf(`[data-theme-id="%s"]`, id)).MustClick()
		awaitPage(target, `() => !document.querySelector('dialog[aria-labelledby="theme-picker-heading"]').open`)
	}

	if len(viewOnly) > 0 && viewOnly[0] == "marketplace-tours" {
		replay := func(target *rod.Page) {
			t.Helper()
			target.MustActivate()
			awaitPage(target, `()=>!!document.querySelector('[data-guide-trigger]') && !document.querySelector('[data-guide-trigger]').disabled`)
			awaitPage(target, `()=>{const button=document.querySelector('[data-guide-trigger]');return button.textContent.trim().length>0 && button.scrollWidth<=button.clientWidth && (document.documentElement.lang!=='en' || button.textContent==='Guide')}`)
			target.MustElement("[data-guide-trigger]").MustClick()
			awaitPage(target, `()=>{const next=document.querySelector('.tour-overlay[open] [data-tour-next]');return next && !next.disabled && document.activeElement===next}`)
		}
		walk := func(target *rod.Page, titles []string) {
			t.Helper()
			for i, title := range titles {
				awaitPage(target, fmt.Sprintf(`()=>document.querySelector('.tour-overlay[open] #tour-heading')?.textContent===%q && document.querySelector('.tour-overlay[open] .progress')?.textContent.trim()===%q && !!document.querySelector('.tour-overlay[open] .spotlight')`, title, fmt.Sprintf("%d / %d", i+1, len(titles))))
				awaitPage(target, `()=>{const b=document.querySelector('.tour-overlay[open] .tour-card').getBoundingClientRect();return b.left>=15 && b.top>=15 && b.right<=innerWidth-15 && b.bottom<=innerHeight-15}`)
				if title == "Marketplace" {
					awaitPage(target, `()=>document.querySelector('#tour-description').textContent.includes('items, vehicles, and homes')`)
				}
				// Instructions and spotlights must describe the current form, not another type.
				awaitPage(target, `()=>{
				 const editor=document.querySelector('.item-listing-editor.listing-details');if(!editor)return true;
				 const kind=editor.dataset.listingType,copy=document.querySelector('#tour-description').textContent,title=document.querySelector('#tour-heading').textContent;
				 if(kind==='items' && /\b(homes?|rent|rental|room|vehicles?)\b/i.test(copy))return false;
				 if(kind==='vehicles' && /\b(homes?|rent|rental|room)\b/i.test(copy))return false;
				 if(title==='About this vehicle' && /mileage/.test(copy)!==!!document.querySelector('#listing-mileage'))return false;
				 if(title==='Advanced Details' && /date available/.test(copy)!==!!document.querySelector('#listing-date-available'))return false;
				 if(title==='Item details')return !!document.querySelector('[data-tour="item-details"] #listing-title');
				 if(title==='Price' || title==='Price per month'){
				  const input=document.querySelector('#listing-room-price')||document.querySelector('#listing-price'),a=input.getBoundingClientRect(),b=document.querySelector('.tour-overlay[open] .spotlight').getBoundingClientRect();
				  if(a.left<b.left || a.right>b.right || a.top<b.top || a.bottom>b.bottom)return false;
				  if(kind==='homes'){const room=!!document.querySelector('#listing-room-price'),rent=!!document.querySelector('#listing-private-room');return room?/monthly rent for this room/.test(copy):rent?/monthly rent for the whole property/.test(copy):/total sale price|asking price for this property/.test(copy)}
				  return kind==='items'?/price for your item/.test(copy):/price for this vehicle/.test(copy);
				 }
				 return true;
				}`)
				if *uiArtifactDir != "" && (title == "Price" || title == "Price per month") {
					kind := target.MustEval(`()=>document.querySelector('.item-listing-editor.listing-details').dataset.listingType`).Str()
					data, err := target.Screenshot(false, &proto.PageCaptureScreenshot{})
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-"+kind+"-price-guide.png"), data, 0600); err != nil {
						t.Fatal(err)
					}
				}
				if *uiArtifactDir != "" && (title == "Publish selected" || title == "Save listing") {
					data, err := target.Screenshot(false, &proto.PageCaptureScreenshot{})
					if err != nil {
						t.Fatal(err)
					}
					filename := "postika-marketplace-tour-en.png"
					if title == "Save listing" {
						filename = "postika-marketplace-editor-tour-en.png"
					}
					if err := os.WriteFile(filepath.Join(*uiArtifactDir, filename), data, 0600); err != nil {
						t.Fatal(err)
					}
				}
				target.MustElement(".tour-overlay[open] [data-tour-next]").MustClick()
			}
			awaitPage(target, `()=>!document.querySelector('.tour-overlay[open]')`)
		}
		// Existing groups tour now introduces the Marketplace header button.
		replay(page)
		walk(page, []string{"Accounts", "Create post", "Fetch posts from a Facebook page", "Select groups", "Interval between posts", "Post or schedule", "Posting logs", "Marketplace", "Languages", "Themes"})
		page.MustEval(`()=>localStorage.removeItem('postika:guided-tour:marketplace:v1')`)
		marketplace := browser.MustPage(server.URL + "/?view=marketplace")
		if err := marketplace.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: 1200, Height: 800, DeviceScaleFactor: 1}); err != nil {
			t.Fatal(err)
		}
		awaitPage(marketplace, `()=>document.querySelector('.tour-overlay[open] #tour-heading')?.textContent==='Take a quick tour of Marketplace?'`)
		marketplace.MustElement(".tour-overlay[open] footer button").MustClick()
		awaitPage(marketplace, `()=>!document.querySelector('.tour-overlay[open]') && localStorage.getItem('postika:guided-tour:marketplace:v1')==='seen'`)
		replay(marketplace)
		walk(marketplace, []string{"Accounts", "Create new listing", "Listing type", "Search listings", "Saved listings", "Publish selected"})
		// Replaying via How to use works even after dismissing the first-use invite.
		replay(marketplace)
		if err := marketplace.Keyboard.Type(input.Tab); err != nil {
			t.Fatal(err)
		}
		awaitPage(marketplace, `()=>document.activeElement.matches('.tour-overlay[open] .ui-dialog-close')`)
		if err := marketplace.Keyboard.Press(input.ShiftLeft); err != nil {
			t.Fatal(err)
		}
		if err := marketplace.Keyboard.Type(input.Tab); err != nil {
			t.Fatal(err)
		}
		// Release Shift explicitly; subsequent clicks should remain ordinary clicks.
		if err := marketplace.Keyboard.Release(input.ShiftLeft); err != nil {
			t.Fatal(err)
		}
		awaitPage(marketplace, `()=>document.activeElement.matches('[data-tour-next]')`)
		if err := marketplace.Keyboard.Type(input.Escape); err != nil {
			t.Fatal(err)
		}
		awaitPage(marketplace, `()=>!document.querySelector('.tour-overlay[open]') && document.activeElement.matches('[data-guide-trigger]')`)
		listing := browser.MustPage(server.URL + "/?view=create-listing")
		if err := listing.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: 1200, Height: 800, DeviceScaleFactor: 1}); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `()=>!!document.querySelector('#create-listing-items')`)
		replay(listing)
		walk(listing, []string{"Accounts", "Item for sale", "Vehicle for sale", "Home for sale or rent"})
		type tourVariant struct {
			kind, vehicleType, offer string
			room                     bool
		}
		variants := []tourVariant{{kind: "items"}}
		for _, vehicleType := range []string{"car-truck", "motorcycle", "powersport", "rv-camper", "trailer", "boat", "commercial-industrial", "other"} {
			variants = append(variants, tourVariant{kind: "vehicles", vehicleType: vehicleType})
		}
		for _, offer := range []string{"", "sale", "rent", "room"} {
			variant := tourVariant{kind: "homes", offer: offer, room: offer == "room"}
			if variant.room {
				variant.offer = "rent"
			}
			variants = append(variants, variant)
		}
		for _, variant := range variants {
			kind := variant.kind
			listing.MustElement("#create-listing-" + kind).MustClick()
			awaitPage(listing, `()=>!!document.querySelector('#listing-price') || !!document.querySelector('#listing-room-price')`)
			if kind == "vehicles" {
				listing.MustElement("#listing-vehicle-type").MustClick()
				listing.MustElement(`#listing-vehicle-type-options [data-value="` + variant.vehicleType + `"]`).MustClick()
			}
			if kind == "homes" && variant.offer != "" {
				listing.MustElement("#listing-home-offer").MustClick()
				listing.MustElement(`#listing-home-offer-options [data-value="` + variant.offer + `"]`).MustClick()
				if variant.room {
					listing.MustElement(`label[for="listing-private-room"]`).MustClick()
				}
			}
			priceSelector := "#listing-price"
			if variant.room {
				priceSelector = "#listing-room-price"
			}
			listing.MustElement(priceSelector).MustInput("123")
			listing.MustElement("#listing-description").MustInput("Keep this draft during the tour")
			before := listing.MustEval(`()=>JSON.stringify([...document.querySelectorAll('.form-pane input,.form-pane textarea')].map(input=>[input.id,input.value,input.checked]))`).Str()
			listing.MustEval(`()=>document.querySelector('.form-scroll').scrollTop=180`)
			scroll := listing.MustEval(`()=>document.querySelector('.form-scroll').scrollTop`).Int()
			replay(listing)
			titles := []string{"Photos and video", "Item details", "Price", "More details", "Listing preferences", "Preview", "Test", "Save listing"}
			if kind == "vehicles" {
				titles = []string{"Vehicle type", "Photos and video", "About this vehicle", "Price", "Location", "Listing preferences", "Preview", "Test", "Save listing"}
			}
			if kind == "homes" {
				titles = []string{"Home for sale or rent"}
				if variant.offer == "rent" {
					titles = append(titles, "This is a private room in a shared property.")
				}
				detailsTitle, priceTitle := "Property Details", "Price"
				if variant.offer == "rent" {
					priceTitle = "Price per month"
				}
				if variant.room {
					detailsTitle = "Room Details"
				}
				titles = append(titles, "Photos and video", detailsTitle, priceTitle, "Address", "Advanced Details", "Listing preferences", "Preview", "Test", "Save listing")
			}
			walk(listing, titles)
			after := listing.MustEval(`()=>JSON.stringify([...document.querySelectorAll('.form-pane input,.form-pane textarea')].map(input=>[input.id,input.value,input.checked]))`).Str()
			if before != after || listing.MustEval(`()=>document.querySelector('.form-scroll').scrollTop`).Int() != scroll {
				t.Fatalf("%+v tour changed the draft or scroll position", variant)
			}
			listing.MustElement(".previous").MustClick()
			awaitPage(listing, `()=>!!document.querySelector('#create-listing-items')`)
		}
		// Arabic uses the same controls and must fit in the smaller RTL window.
		page.MustEval(`()=>localStorage.setItem('postika:language','ar')`)
		rtl := browser.MustPage(server.URL + "/?view=marketplace")
		if err := rtl.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: 800, Height: 700, DeviceScaleFactor: 1}); err != nil {
			t.Fatal(err)
		}
		awaitPage(rtl, `()=>document.documentElement.lang==='ar' && document.documentElement.dir==='rtl' && !!document.querySelector('.empty')`)
		replay(rtl)
		awaitPage(rtl, `()=>document.querySelector('.tour-overlay[open]')?.dir==='rtl' && !/Marketplace listings/.test(document.querySelector('#tour-description').textContent)`)
		for i := 0; i < 6; i++ {
			awaitPage(rtl, `()=>{const b=document.querySelector('.tour-overlay[open] .tour-card').getBoundingClientRect();return b.left>=15 && b.top>=15 && b.right<=innerWidth-15 && b.bottom<=innerHeight-15 && !!document.querySelector('.tour-overlay[open] .spotlight')}`)
			if *uiArtifactDir != "" && i == 5 {
				data, err := rtl.Screenshot(false, &proto.PageCaptureScreenshot{})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-marketplace-tour-ar.png"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			rtl.MustElement(".tour-overlay[open] [data-tour-next]").MustClick()
		}
		awaitPage(rtl, `()=>!document.querySelector('.tour-overlay[open]')`)
		if marketplacePublishes.Load() != 0 || createListingOpens.Load() != 0 || locationOpens.Load() != 0 {
			t.Fatal("Tour performed a native action")
		}
		return
	}

	if len(viewOnly) > 0 && viewOnly[0] == "marketplace-publish" {
		listing, err := browser.Page(proto.TargetCreateTarget{URL: server.URL + "/?view=marketplace"})
		if err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `()=>document.querySelector('.empty h2')?.textContent==='No saved listings yet' && !!document.querySelector('.marketplace-toolbar')`)
		_, err = listing.Eval(`async ()=>{
		 const db=await new Promise((resolve,reject)=>{const r=indexedDB.open('postika-marketplace-drafts',1);r.onsuccess=()=>resolve(r.result);r.onerror=reject});
		 await new Promise((resolve,reject)=>{const tx=db.transaction('items','readwrite');
		 [['items','Item'],['vehicles','Vehicle'],['homes','Sale'],['homes','Room']].forEach(([kind,title],i)=>{
		  const id=String(i);tx.objectStore('items').put({id,profileID:'default',kind,updatedAt:100-i,fields:{title,price:'20',vehicleType:'car-truck',homeOffer:i===3?'rent':'sale',privateRoom:i===3},photos:[{name:'photo.png',type:'image/png',lastModified:1,data:new Uint8Array([1,2,3]).buffer}]},['listing','default',id]);
		 });tx.oncomplete=resolve;tx.onerror=reject});db.close();window.dispatchEvent(new Event('postika:listings-changed'));
		}`)
		if err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `()=>document.querySelectorAll('tbody tr').length===4`)
		listing.MustElement(`label[for="marketplace-select-all"]`).MustClick()
		awaitPage(listing, `()=>document.querySelector('.marketplace-toolbar .action-button--primary').textContent.includes('(4)')`)
		listing.MustElement(".marketplace-toolbar .action-button--primary").MustClick()
		awaitPage(listing, `()=>document.querySelector('.test-status')?.textContent.includes('Publish sent to Facebook') && document.querySelector('.test-actions button')?.textContent.includes('Next listing (2 / 4)') && !document.querySelector('#marketplace-select-0').checked`)
		if marketplacePublishes.Load() != 1 {
			t.Fatal("First listing was not published exactly once")
		}
		listing.MustElement(".test-actions button").MustClick()
		awaitPage(listing, `()=>document.querySelector('.test-status')?.textContent.includes('Could not confirm whether Publish was sent') && document.querySelector('.test-actions button')?.textContent.includes('Next listing (3 / 4)') && !document.querySelector('#marketplace-select-1').checked`)
		if marketplacePublishes.Load() != 2 {
			t.Fatal("Uncertain publication was retried automatically")
		}
		listing.MustElement(".test-actions button").MustClick()
		awaitPage(listing, `()=>document.querySelector('.test-error')?.textContent.includes('Fixture preparation failed') && document.querySelector('.test-actions button')?.textContent==='Try again' && document.querySelector('#marketplace-select-2').checked`)
		listing.MustElement(".test-actions button").MustClick()
		awaitPage(listing, `()=>document.querySelector('.test-actions button')?.textContent.includes('Next listing (4 / 4)')`)
		listing.MustElement(".test-actions button").MustClick()
		awaitPage(listing, `()=>document.querySelector('.test-status')?.textContent.includes('Publish sent to Facebook') && document.querySelectorAll('.test-actions button').length===0 && [...document.querySelectorAll('tbody input[type=checkbox]')].every(input=>!input.checked)`)
		if marketplacePublishes.Load() != 5 {
			t.Fatal("Publish queue skipped or repeated a listing")
		}
		return
	}

	if len(viewOnly) > 0 && viewOnly[0] == "house-location" {
		listing, err := browser.Page(proto.TargetCreateTarget{URL: server.URL + "/?view=create-listing"})
		if err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `()=>!!document.querySelector('#create-listing-homes')`)
		listing.MustElement("#create-listing-homes").MustClick()
		awaitPage(listing, `()=>!!document.querySelector('#listing-location')`)
		listing.MustElement("#listing-location").MustInput("langley ")
		awaitPage(listing, `()=>document.querySelector('#location-search-dialog')?.open`)
		listing.MustElement("#location-search-dialog .location-continue").MustClick()
		awaitPage(listing, `()=>!document.querySelector('#location-search-dialog')`)
		locationState.Store("ready")
		awaitPage(listing, `()=>document.querySelector('#listing-location-option-0')?.textContent.includes('Langley')`)
		listing.MustElement("#listing-location-option-0").MustClick()
		awaitPage(listing, `()=>document.querySelector('#listing-location').value==='Langley, BC, Canada'`)
		listing.MustElement("#listing-price").MustClick()
		listing.MustElement("#listing-location").MustSelectAllText().MustInput("nairobi")
		awaitPage(listing, `()=>document.querySelector('#listing-location').getAttribute('aria-invalid')==='false'`)
		awaitPage(listing, `()=>document.querySelectorAll('#listing-location-options [role=option]').length===3 && document.querySelector('#listing-location-option-0')?.textContent.includes('Nairobi Pl, Oakland')`)
		listing.MustElement("#listing-price").MustClick()
		awaitPage(listing, `()=>document.querySelector('#listing-location').getAttribute('aria-invalid')==='true'`)
		listing.MustElement("#listing-location").MustClick()
		awaitPage(listing, `()=>document.querySelector('#listing-location').getAttribute('aria-invalid')==='false' && !!document.querySelector('#listing-location-option-0')`)
		listing.MustElement("#listing-location-option-0").MustClick()
		awaitPage(listing, `()=>document.querySelector('#listing-location').value==='Nairobi Pl, Oakland, CA 94605, United States' && document.querySelector('#listing-location').getAttribute('aria-invalid')==='false'`)
		if locationOpens.Load() != 1 || locationSearchCalls.Load() != 2 {
			t.Fatalf("Editing a selected address repeated setup or skipped search: opens=%d searches=%d", locationOpens.Load(), locationSearchCalls.Load())
		}
		return
	}

	if len(viewOnly) > 0 && viewOnly[0] == "marketplace" {
		marketplace, err := browser.Page(proto.TargetCreateTarget{URL: server.URL + "/?view=marketplace"})
		if err != nil {
			t.Fatal(err)
		}
		for _, width := range []int{1200, 800} {
			if err := marketplace.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: width, Height: 800, DeviceScaleFactor: 1}); err != nil {
				t.Fatal(err)
			}
			awaitPage(marketplace, `() => document.title==='Marketplace · Postika' && document.querySelector('main[aria-label="Marketplace"]')?.children.length===0 && !document.querySelector('#post-body') && document.querySelectorAll('.window-controls button').length===3 && [...document.querySelectorAll('.app-menu button')].some(b=>b.textContent==='Marketplace') && document.querySelector('.window-controls').getBoundingClientRect().right<=innerWidth`)
			awaitPage(marketplace, `() => { const nav=document.querySelector('.marketplace-toolbar'), filter=nav?.querySelector('[role=combobox]'), create=nav?.querySelector('.create-listing'); return nav && filter && create && !create.disabled && create.textContent.includes('Create new listing') && nav.getBoundingClientRect().top>=document.querySelector('.top-bar').getBoundingClientRect().bottom && filter.getBoundingClientRect().right<create.getBoundingClientRect().left; }`)
			marketplace.MustElement(".filter-trigger").MustClick()
			awaitPage(marketplace, `() => JSON.stringify([...document.querySelectorAll('#marketplace-listing-types [role=option]')].map(o=>o.textContent.trim()))===JSON.stringify(['All listing types','Items for sale','Vehicles for sale','Homes for rent or sale'])`)
			if err := marketplace.Keyboard.Type(input.ArrowDown, input.Enter); err != nil {
				t.Fatal(err)
			}
			awaitPage(marketplace, `() => document.querySelector('.filter-trigger span').textContent==='Items for sale' && !document.querySelector('#marketplace-listing-types') && document.activeElement.matches('.filter-trigger')`)
			marketplace.MustElement(".filter-trigger").MustClick()
			marketplace.MustElement("#listing-type-homes").MustClick()
			awaitPage(marketplace, `() => document.querySelector('.filter-trigger span').textContent==='Homes for rent or sale' && !document.querySelector('#marketplace-listing-types')`)
			marketplace.MustElement(".filter-trigger").MustClick()
			if err := marketplace.Keyboard.Type(input.Home, input.Escape); err != nil {
				t.Fatal(err)
			}
			awaitPage(marketplace, `() => document.querySelector('.filter-trigger span').textContent==='Homes for rent or sale' && !document.querySelector('#marketplace-listing-types')`)
			marketplace.MustElement(".filter-trigger").MustClick()
			marketplace.MustElement("main").MustClick()
			awaitPage(marketplace, `() => !document.querySelector('#marketplace-listing-types')`)
			marketplace.MustElement(".filter-trigger").MustClick()
			marketplace.MustElement("#listing-type-all").MustClick()
			if _, err := marketplace.Eval(fmt.Sprintf(`() => {document.documentElement.dataset.theme=%q}`, map[bool]string{true: "dark", false: "light"}[width == 800])); err != nil {
				t.Fatal(err)
			}
			marketplace.MustElement(".filter-trigger").MustClick()
			if *uiArtifactDir != "" {
				if err := os.MkdirAll(*uiArtifactDir, 0755); err != nil {
					t.Fatal(err)
				}
				data, err := marketplace.Screenshot(false, &proto.PageCaptureScreenshot{})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(*uiArtifactDir, fmt.Sprintf("postika-marketplace-%d.png", width)), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := marketplace.Keyboard.Type(input.Escape); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := marketplace.Eval(`() => {document.documentElement.dir='rtl'}`); err != nil {
			t.Fatal(err)
		}
		marketplace.MustElement(".filter-trigger").MustClick()
		awaitPage(marketplace, `() => {const menu=document.querySelector('#marketplace-listing-types').getBoundingClientRect(), filter=document.querySelector('.filter-trigger').getBoundingClientRect(), create=document.querySelector('.create-listing').getBoundingClientRect(); return menu.left>=0 && menu.right<=innerWidth && create.right<filter.left;}`)
		marketplace.MustElement(".create-listing").MustClick()
		awaitPage(marketplace, `() => document.querySelector('.create-listing').getAttribute('aria-busy')==='false' && !document.querySelector('.create-error')`)
		if createListingOpens.Load() != 1 {
			t.Fatal("Create new listing did not call the native window opener")
		}
		listing, err := browser.Page(proto.TargetCreateTarget{URL: server.URL + "/?view=create-listing"})
		if err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.title==='Create new listing · Postika' && document.querySelector('#listing-type-heading')?.textContent==='Choose listing type' && document.querySelectorAll('.listing-types button').length===3 && !document.querySelector('.marketplace-toolbar') && !document.querySelector('#post-body') && document.querySelectorAll('.window-controls button').length===3`)
		awaitPage(listing, `() => !document.querySelector('.listing-types [aria-checked]') && !document.querySelector('.selected-check') && [...document.querySelectorAll('.listing-type')].every(b=>b.tabIndex===0)`)
		for _, kind := range []string{"items", "vehicles", "homes"} {
			if kind == "items" {
				listing.MustElement("#create-listing-" + kind).MustClick()
			} else {
				listing.MustElement("#create-listing-" + kind).MustFocus()
				key := input.Enter
				if kind == "homes" {
					key = input.Space
				}
				if err := listing.Keyboard.Type(key); err != nil {
					t.Fatal(err)
				}
			}
			awaitPage(listing, fmt.Sprintf(`() => document.querySelector('.listing-details')?.dataset.listingType===%q && !document.querySelector('.listing-types') && document.activeElement.id==='listing-step-heading'`, kind))
			listing.MustElement(".listing-details .previous").MustClick()
			awaitPage(listing, fmt.Sprintf(`() => document.querySelectorAll('.listing-type').length===3 && !document.querySelector('.selected-check') && !document.querySelector('.listing-type[aria-checked]') && document.activeElement.id===%q`, "create-listing-"+kind))
		}
		for _, width := range []int{1200, 800} {
			if err := listing.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: width, Height: 800, DeviceScaleFactor: 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := listing.Eval(fmt.Sprintf(`() => {document.documentElement.dataset.theme=%q;document.activeElement?.blur()}`, map[bool]string{true: "dark", false: "light"}[width == 800])); err != nil {
				t.Fatal(err)
			}
			awaitPage(listing, `() => {const cards=[...document.querySelectorAll('.listing-type')].map(e=>e.getBoundingClientRect());return cards.every(c=>c.top===cards[0].top && Math.abs(c.width-cards[0].width)<1 && c.left>=0 && c.right<=innerWidth) && document.querySelector('.create-listing-step').scrollWidth<=innerWidth;}`)
			if *uiArtifactDir != "" {
				data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(*uiArtifactDir, fmt.Sprintf("postika-create-listing-%d.png", width)), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		if _, err := listing.Eval(`() => {document.documentElement.dir='rtl'}`); err != nil {
			t.Fatal(err)
		}
		listing.MustElement("#create-listing-items").MustClick()
		awaitPage(listing, `() => document.querySelector('.listing-details')?.dataset.listingType==='items' && document.activeElement.id==='listing-step-heading'`)
		awaitPage(listing, `() => !document.querySelector('.save-draft').disabled && document.querySelector('#listing-title') && document.querySelector('.preview-empty') && document.querySelector('.form-footer button').disabled`)
		for _, width := range []int{1200, 800} {
			if err := listing.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: width, Height: 800, DeviceScaleFactor: 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := listing.Eval(fmt.Sprintf(`() => {document.documentElement.dir='ltr';document.documentElement.dataset.theme=%q;}`, map[bool]string{true: "dark", false: "light"}[width == 800])); err != nil {
				t.Fatal(err)
			}
			awaitPage(listing, `() => {const form=document.querySelector('.form-pane').getBoundingClientRect(),preview=document.querySelector('.preview-pane').getBoundingClientRect();return form.right<=preview.left+1 && preview.right<=innerWidth && document.querySelector('.form-scroll').clientHeight<document.querySelector('.form-pane').clientHeight;}`)
			if *uiArtifactDir != "" {
				data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(*uiArtifactDir, fmt.Sprintf("postika-item-editor-%d.png", width)), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		listing.MustElement("#listing-title").MustInput("Desk lamp")
		listing.MustElement("#listing-price").MustInput("1250")
		awaitPage(listing, `() => document.querySelector('.form-pane').getBoundingClientRect().width>=359 && ['listing-title','listing-price'].every(id=>{const input=document.getElementById(id),label=input.closest('.text-field').querySelector('label');return input.getBoundingClientRect().height>=58 && label.getBoundingClientRect().bottom<=input.getBoundingClientRect().top+parseFloat(getComputedStyle(input).paddingTop)+1;})`)
		listing.MustElement(".more-details summary").MustClick()
		listing.MustElement("#listing-availability").MustClick()
		awaitPage(listing, `() => {const options=[...document.querySelectorAll('#listing-availability-options [role=option]')];return options.length===2 && options[0].dataset.value==='single' && options[0].getAttribute('aria-selected')==='true' && options[1].dataset.value==='in-stock' && options[1].querySelector('.option-copy > span').textContent==='List as In Stock' && options.every(option=>!!option.querySelector('.option-hint'));}`)
		if *uiArtifactDir != "" {
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-item-availability.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := listing.Keyboard.Type(input.ArrowDown, input.Enter); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => !document.querySelector('#listing-availability-options') && document.querySelector('#listing-availability').textContent.trim()==='List as In Stock'`)

		listing.MustElement("#listing-description").MustInput("A reading lamp with an adjustable arm.")
		awaitPage(listing, `() => document.querySelector('#preview-item-title').textContent==='Desk lamp' && document.querySelector('.preview-price').textContent==='1250' && document.querySelector('.preview-description').textContent==='A reading lamp with an adjustable arm.'`)
		for _, width := range []int{1200, 800} {
			if err := listing.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: width, Height: 800, DeviceScaleFactor: 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := listing.Eval(fmt.Sprintf(`() => {document.documentElement.dataset.theme=%q;const pane=document.querySelector('.form-scroll'),field=document.querySelector('#listing-category').closest('.field-select');pane.scrollBy({top:field.getBoundingClientRect().top-pane.getBoundingClientRect().top});}`, map[bool]string{true: "dark", false: "light"}[width == 800])); err != nil {
				t.Fatal(err)
			}
			listing.MustElement("#listing-category").MustClick()
			awaitPage(listing, `() => document.querySelectorAll('#listing-category-options [role=option]').length===26 && document.querySelectorAll('#listing-category-options [role=group]').length===7 && document.querySelectorAll('#listing-category-options .option-hint').length===12 && document.querySelector('#listing-category-options .group-heading').textContent.trim()==='Home & Garden' && !document.querySelector('select')`)
			awaitPage(listing, `() => {const list=document.querySelector('#listing-category-options').getBoundingClientRect(),pane=document.querySelector('.form-scroll').getBoundingClientRect();return list.top>=pane.top && list.bottom<=pane.bottom+1;}`)
			if *uiArtifactDir != "" {
				data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(*uiArtifactDir, fmt.Sprintf("postika-item-categories-%d.png", width)), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := listing.Keyboard.Type(input.Escape); err != nil {
				t.Fatal(err)
			}
		}
		listing.MustElement("#listing-category").MustClick()
		if err := listing.Keyboard.Type(input.End); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => {const list=document.querySelector('#listing-category-options'),option=list.querySelector('[data-value=vehicles]'),bounds=list.getBoundingClientRect(),row=option.getBoundingClientRect();return document.querySelector('#listing-category').getAttribute('aria-activedescendant')===option.id && row.top>=bounds.top && row.bottom<=bounds.bottom+1;}`)
		if err := listing.Keyboard.Type(input.Enter); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelector('#listing-category').textContent.trim()==='Vehicles' && !document.querySelector('#listing-category-options')`)
		listing.MustElement("#listing-category").MustClick()
		if err := listing.Keyboard.Type(input.Home, input.ArrowDown, input.Enter); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelector('#listing-category').textContent.trim()==='Furniture' && document.activeElement.id==='listing-category'`)
		listing.MustElement("#listing-condition").MustClick()
		awaitPage(listing, `() => JSON.stringify([...document.querySelectorAll('#listing-condition-options [role=option] .option-copy')].map(e=>e.textContent.trim()))===JSON.stringify(['New','Used - Like New','Used - Good','Used - Fair']) && !document.querySelector('#listing-condition-options [aria-selected=true]')`)
		if *uiArtifactDir != "" {
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-item-conditions.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := listing.Keyboard.Type(input.ArrowDown, input.ArrowDown, input.Enter); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelector('#listing-condition').textContent.trim()==='Used - Good' && document.activeElement.id==='listing-condition' && !document.querySelector('#listing-condition-options')`)
		awaitPage(listing, `() => ['listing-category','listing-condition'].every(id=>{const button=document.getElementById(id),label=button.closest('.field-select').querySelector('label');return button.getBoundingClientRect().height>=58 && label.getBoundingClientRect().bottom<button.querySelector('span').getBoundingClientRect().top;})`)
		if *uiArtifactDir != "" {
			for _, width := range []int{1200, 800} {
				if err := listing.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: width, Height: 800, DeviceScaleFactor: 1}); err != nil {
					t.Fatal(err)
				}
				if _, err := listing.Eval(fmt.Sprintf(`() => {document.documentElement.dataset.theme=%q;const pane=document.querySelector('.form-scroll'),price=document.querySelector('#listing-price');pane.scrollBy({top:price.getBoundingClientRect().top-pane.getBoundingClientRect().top-12});}`, map[bool]string{true: "dark", false: "light"}[width == 800])); err != nil {
					t.Fatal(err)
				}
				data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(*uiArtifactDir, fmt.Sprintf("postika-item-fields-%d.png", width)), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		listing.MustElement("#language-profile").MustClick()
		listing.MustElement(`[data-profile-id="sw"]`).MustClick()
		awaitPage(listing, `() => document.documentElement.lang==='sw' && document.querySelector('#listing-category').textContent.trim()==='Samani' && document.querySelector('#listing-condition').textContent.trim()==='Imetumika - Hali nzuri'`)
		listing.MustElement("#listing-category").MustClick()
		awaitPage(listing, `() => document.querySelector('#listing-category-options .group-heading').textContent.trim()==='Nyumbani na bustani' && document.querySelector('#listing-category-options .option-hint').textContent.trim()==='Usafirishaji unapatikana'`)
		listing.MustElement("#language-profile").MustClick()
		listing.MustElement(`[data-profile-id="en"]`).MustClick()
		awaitPage(listing, `() => document.documentElement.lang==='en' && document.querySelector('#listing-category').textContent.trim()==='Furniture'`)
		awaitPage(listing, `() => document.querySelector('.preview-attributes dd').textContent.trim()==='Used - Good' && [...document.querySelectorAll('.meetup-options input, .listing-preferences input')].every(input=>!input.checked) && document.querySelector('[role=progressbar]').getAttribute('aria-valuenow')==='1'`)
		listing.MustElement(".tags-field").MustClick()
		awaitPage(listing, `() => document.activeElement.id==='listing-tags'`)
		listing.MustElement("#listing-title").MustClick()
		listing.MustElement(`label[for="listing-tags"]`).MustClick()
		awaitPage(listing, `() => document.activeElement.id==='listing-tags'`)
		awaitPage(listing, `() => !document.querySelector('.preview-tags') && document.querySelector('.tags-field').getBoundingClientRect().height<90 && document.querySelector('#listing-tags').getBoundingClientRect().top-document.querySelector('.tags-field').getBoundingClientRect().top<40`)
		if *uiArtifactDir != "" {
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-item-tags-empty-focus.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		for _, tag := range []string{"lamp", "decor", "vintage"} {
			listing.MustElement("#listing-tags").MustInput(tag)
			if err := listing.Keyboard.Type(input.Enter); err != nil {
				t.Fatal(err)
			}
		}
		awaitPage(listing, `() => document.querySelectorAll('.tags-field li').length===3 && [...document.querySelectorAll('.preview-tags li')].map(tag=>tag.textContent).join(',')==='lamp,decor,vintage' && document.querySelector('#listing-tags').value==='' && document.activeElement.id==='listing-tags'`)
		if *uiArtifactDir != "" {
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-item-tags.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if *uiArtifactDir != "" {
			if err := listing.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: 1200, Height: 800, DeviceScaleFactor: 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := listing.Eval(`() => {document.querySelector('.tags-field').scrollIntoView({block:'center'});document.querySelector('.preview-details').scrollTop=0;}`); err != nil {
				t.Fatal(err)
			}
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-item-tags-preview.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}

		listing.MustElement("#listing-tags").MustInput("modern")
		listing.MustElement(".add-tag").MustClick()
		awaitPage(listing, `() => document.querySelectorAll('.tags-field li').length===4 && document.querySelectorAll('.preview-tags li').length===4 && document.querySelector('#listing-tags').value==='' && document.activeElement.id==='listing-tags'`)
		listing.MustElement(`[aria-label="Remove modern"]`).MustClick()
		listing.MustElement(`[aria-label="Remove decor"]`).MustClick()
		listing.MustElement("#listing-tags").MustInput("LAMP")
		if err := listing.Keyboard.Type(input.Enter); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelectorAll('.tags-field li').length===2 && [...document.querySelectorAll('.preview-tags li')].map(tag=>tag.textContent).join(',')==='lamp,vintage'`)
		listing.MustElement("#listing-tags").MustInput("tag-0,tag-1,tag-2,tag-3,tag-4,tag-5,tag-6,tag-7,tag-8,tag-9,tag-10,tag-11,tag-12,tag-13,tag-14,tag-15,tag-16,tag-17,tag-18,tag-19,tag-20")
		if err := listing.Keyboard.Type(input.Enter); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelectorAll('.tags-field li').length===20 && document.querySelector('#listing-tags').getAttribute('aria-invalid')==='true'`)
		if err := listing.Keyboard.Type(input.Backspace); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelectorAll('.tags-field li').length===19`)
		listing.MustElement("#listing-tags").MustInput("lighting")
		listing.MustElement(`label:has(#listing-public-meetup)`).MustClick()
		listing.MustElement(`label:has(#listing-door-pickup)`).MustClick()
		// Observe actual thumb movement between its endpoints in both reading
		// directions, rather than only checking the declared CSS duration.
		for _, direction := range []string{"ltr", "rtl"} {
			result, err := listing.Eval(`async (direction) => {
			  const control=document.querySelector('#listing-promote'), root=control.closest('.listing-switch'), previous=root.dir;
			  root.dir=direction;
			  const x=()=>new DOMMatrixReadOnly(getComputedStyle(control.parentElement.querySelector('.switch-thumb')).transform).m41;
			  const wait=ms=>new Promise(resolve=>setTimeout(resolve,ms));
			  await wait(300);const before=x();control.click();await wait(40);const during=x();await wait(300);const after=x();
			  control.click();await wait(300);const restored=x();root.dir=previous;
			  const distance=after-before; const thumb=control.parentElement.querySelector('.switch-thumb').getBoundingClientRect(),track=control.parentElement.querySelector('.switch-track').getBoundingClientRect(); const pass=Math.abs(during-before)>0 && Math.abs(during-before)<Math.abs(distance) && Math.abs(distance)>10 && Math.abs(restored-before)<.01 && thumb.left>=track.left && thumb.right<=track.right && (direction==='rtl'?distance<0:distance>0); return pass?'':JSON.stringify({direction,before,during,after,restored,computedDirection:getComputedStyle(control).direction});
			}`, direction)
			if err != nil || result.Value.Str() != "" {
				t.Fatalf("switch did not move smoothly in %s: %v %v", direction, result, err)
			}
		}
		if err := (proto.EmulationSetEmulatedMedia{Features: []*proto.EmulationMediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}}).Call(listing); err != nil {
			t.Fatal(err)
		}
		result, err := listing.Eval(`() => {
		  const control=document.querySelector('#listing-promote');control.click();
		  const style=getComputedStyle(control.parentElement.querySelector('.switch-thumb')),x=new DOMMatrixReadOnly(style.transform).m41;
		  const instant=style.transitionDuration.split(',').every(value=>parseFloat(value)===0) && x>10;
		  const button=getComputedStyle(document.querySelector('.save-draft'));
		  control.click();return instant && button.transitionDuration.split(',').every(value=>parseFloat(value)===0);
		}`)
		if err != nil || !result.Value.Bool() {
			t.Fatalf("reduced motion did not make controls immediate: %v %v", result, err)
		}
		if err := (proto.EmulationSetEmulatedMedia{Features: []*proto.EmulationMediaFeature{{Name: "prefers-reduced-motion", Value: "no-preference"}}}).Call(listing); err != nil {
			t.Fatal(err)
		}
		listing.MustElement(`label[for="listing-promote"]`).MustClick()
		listing.MustElement(`label[for="listing-hide-friends"]`).Timeout(5 * time.Second).MustClick()
		awaitPage(listing, `() => document.querySelectorAll('.tags-field li').length===20 && document.querySelector('#listing-public-meetup').checked && document.querySelector('#listing-door-pickup').checked && !document.querySelector('#listing-door-dropoff').checked && document.querySelector('#listing-promote').checked && document.querySelector('#listing-hide-friends').checked && document.querySelector('.preview-meetups').textContent.includes('Public meetup') && document.querySelector('.preview-meetups').textContent.includes('Door pickup')`)
		listing.MustElement("#listing-location").MustClick()
		awaitPage(listing, `() => document.activeElement.id==='listing-location' && !document.querySelector('#location-search-dialog')`)
		listing.MustElement("#listing-location").MustInput("N")
		awaitPage(listing, `() => document.querySelector('#location-search-dialog')?.open && !document.querySelector('#location-search-dialog header, #location-search-dialog .account-name, #location-search-dialog .ui-dialog-close') && document.querySelector('#location-search-hint').textContent.startsWith('We need to open Facebook') && document.activeElement.textContent==='Cancel'`)
		if locationOpens.Load() != 0 {
			t.Fatal("location focus opened Chrome before consent")
		}
		if *uiArtifactDir != "" {
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-location-search-dialog.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		listing.MustElement("#location-search-dialog .action-button--secondary").MustClick()
		awaitPage(listing, `() => !document.querySelector('#location-search-dialog') && document.activeElement.id==='listing-location' && document.querySelector('#listing-title').value==='Desk lamp' && document.querySelector('#listing-location').value==='N'`)
		if locationOpens.Load() != 0 {
			t.Fatal("cancelling location setup opened Chrome")
		}
		listing.MustElement(".location-status-action").MustClick()
		awaitPage(listing, `() => document.querySelector('#location-search-dialog')?.open`)
		failLocationOpen.Store(true)
		listing.MustElement(".location-continue").MustClick()
		awaitPage(listing, `() => !!document.querySelector('#location-search-dialog [role=alert]') && !document.querySelector('.location-continue').disabled`)
		listing.MustElement(".location-continue").MustClick()
		awaitPage(listing, `() => !document.querySelector('#location-search-dialog') && document.activeElement.id==='listing-location'`)
		if locationOpens.Load() != 2 || locationProfile.Load() != "default" {
			t.Fatal("location setup opened the wrong account")
		}

		awaitPage(listing, `() => document.querySelector('.location-status')?.textContent.includes('Your login will be detected automatically.') && !!document.querySelector('.location-status-action')`)
		if *uiArtifactDir != "" {
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-marketplace-login-wait.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		listing.MustElement(".location-status-action").MustClick()
		awaitPage(listing, `() => !document.querySelector('.location-status')`)
		if locationCancels.Load() != 1 {
			t.Fatal("location login wait was not cancelled")
		}
		listing.MustElement(".location-status-action").MustClick()
		awaitPage(listing, `() => document.querySelector('#location-search-dialog')?.open`)
		listing.MustElement(".location-continue").MustClick()
		awaitPage(listing, `() => !document.querySelector('#location-search-dialog') && document.querySelector('.location-status')?.textContent.includes('Your login will be detected automatically.')`)
		locationState.Store("expanding_details")
		awaitPage(listing, `() => document.querySelector('.location-status')?.textContent.includes('Preparing Marketplace…') && !!document.querySelector('.location-status-action')`)
		locationState.Store("details_error")
		awaitPage(listing, `() => document.querySelector('.location-status')?.textContent.includes('Could not expand More details. Please try again.') && document.querySelector('.location-status-action')?.textContent==='Continue to Facebook'`)
		locationState.Store("capturing_location")
		awaitPage(listing, `() => document.querySelector('.location-status')?.textContent.includes('Searching…') && document.querySelector('.location-status-action')?.textContent==='Cancel' && !document.querySelector('.location-status [role=alert]')`)
		locationState.Store("ready")
		awaitPage(listing, `() => document.querySelector('.notification-bar[data-kind=success]')?.textContent.includes('Location search is ready.') && document.activeElement?.id==='listing-location' && !document.querySelector('.location-status')`)
		awaitPage(listing, `() => document.querySelector('#listing-location').value==='N' && document.querySelectorAll('#listing-location-options [role=option]').length===1`)
		if *uiArtifactDir != "" {
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-location-results.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		listing.MustElement(".notification-close").MustClick()
		awaitPage(listing, `() => !document.querySelector('.notification-bar') && document.activeElement?.id==='listing-location'`)
		// Shared bars support every semantic state, descriptions, actions and
		// persistent errors. They do not take focus away from the current field.
		if _, err := listing.Eval(`() => {
		  for(const [kind,message] of [['info','Information'],['success','Completed'],['warning','Needs attention'],['error','Could not complete']])
		    window.dispatchEvent(new CustomEvent('postika:notification',{detail:{id:kind,kind,message,description:'Notification detail for this action.',duration:0,actionLabel:kind==='error'?'Try again':'',onaction:()=>document.body.dataset.notificationAction='done'}}));
		}`); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelectorAll('.notification-bar').length===3 && !document.querySelector('.notification-bar[data-kind=info]') && document.querySelector('.notification-bar[data-kind=error]')?.getAttribute('role')==='alert' && document.activeElement?.id==='listing-location'`)
		listing.MustElement(".notification-action").MustClick()
		awaitPage(listing, `() => document.body.dataset.notificationAction==='done'`)
		for _, width := range []int{1200, 800} {
			if err := listing.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: width, Height: 800, DeviceScaleFactor: 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := listing.Eval(fmt.Sprintf(`() => {document.documentElement.dataset.theme=%q}`, map[bool]string{true: "dark", false: "light"}[width == 800])); err != nil {
				t.Fatal(err)
			}
			awaitPage(listing, `() => Array.from(document.querySelectorAll('.notification-bar')).every(bar=>{const r=bar.getBoundingClientRect();return r.left>=0 && r.right<=innerWidth && r.top>=0 && r.bottom<=innerHeight})`)
			if *uiArtifactDir != "" {
				data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(*uiArtifactDir, fmt.Sprintf("postika-notifications-%d.png", width)), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		for range 3 {
			listing.MustElement(".notification-close").MustClick()
		}
		awaitPage(listing, `() => !document.querySelector('.notification-bar')`)
		if _, err := listing.Eval(`() => {
		  document.querySelector('#listing-location').focus();
		  window.dispatchEvent(new CustomEvent('postika:notification',{detail:{id:'pause-test',message:'Temporary information',duration:400}}));
		}`); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => !!document.querySelector('.notification-close')`)
		listing.MustElement(".notification-close").MustFocus()
		time.Sleep(500 * time.Millisecond)
		awaitPage(listing, `() => !!document.querySelector('.notification-bar[data-kind=info]')`)
		listing.MustElement("#listing-location").MustFocus()
		awaitPage(listing, `() => !document.querySelector('.notification-bar')`)
		// Unselected text is invalid after leaving the field, including a
		// pointer click on a non-focusable area of the preview.
		listing.MustElement("#listing-location").MustSelectAllText().MustInput("nairobi")
		awaitPage(listing, `() => !!document.querySelector('#listing-location-options [role=option]')`)
		listing.MustElement("#listing-preview-heading").MustClick()
		awaitPage(listing, `() => document.querySelector('#listing-location')?.getAttribute('aria-invalid')==='true' && document.querySelector('#listing-location-error')?.textContent==='Please enter a valid location.' && !document.querySelector('#listing-location-options')`)
		if *uiArtifactDir != "" {
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-location-invalid.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		listing.MustElement("#listing-location").MustSelectAllText().MustInput("Old")
		awaitPage(listing, `() => document.querySelector('#listing-location-options')?.getAttribute('aria-busy')==='true'`)
		time.Sleep(300 * time.Millisecond)
		listing.MustElement("#listing-location").MustSelectAllText().MustInput("Nairobi")
		awaitPage(listing, `() => document.querySelector('#listing-location-options [role=option]')?.textContent.includes('Nairobi, Kenya')`)
		time.Sleep(750 * time.Millisecond)
		awaitPage(listing, `() => !document.querySelector('#listing-location-options')?.textContent.includes('Old City')`)
		listing.MustElement("#listing-location").MustSelectAllText().MustInput("zzzz")
		awaitPage(listing, `() => document.querySelector('#listing-location-options')?.textContent.includes('No locations found.')`)
		listing.MustElement("#listing-location").MustSelectAllText().MustInput("Nairobi")
		awaitPage(listing, `() => !!document.querySelector('#listing-location-option-0')`)
		if err := listing.Keyboard.Type(input.Enter); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelector('#listing-location').value==='Nairobi, Kenya' && document.querySelector('.preview-location')?.textContent==='Nairobi, Kenya' && !document.querySelector('#listing-location-options')`)
		awaitPage(listing, `() => document.querySelector('#listing-location')?.getAttribute('aria-invalid')==='false' && document.querySelector('#listing-location-error')?.getAttribute('aria-hidden')==='true'`)
		listing.MustElement("#listing-sku").MustClick()
		listing.MustElement("#listing-location").MustClick()
		awaitPage(listing, `() => document.activeElement.id==='listing-location' && document.querySelector('#listing-location').value==='Nairobi, Kenya' && !document.querySelector('#location-search-dialog')`)
		if locationOpens.Load() != 3 || locationSearchCalls.Load() < 4 {
			t.Fatal("location typing did not replay in the existing session")
		}

		if *uiArtifactDir != "" {
			for _, width := range []int{1200, 800} {
				if err := listing.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: width, Height: 800, DeviceScaleFactor: 1}); err != nil {
					t.Fatal(err)
				}
				if _, err := listing.Eval(fmt.Sprintf(`() => {document.documentElement.dataset.theme=%q;const pane=document.querySelector('.form-scroll'),section=document.querySelector('.meetup-preferences');pane.scrollBy({top:section.getBoundingClientRect().top-pane.getBoundingClientRect().top-12});}`, map[bool]string{true: "dark", false: "light"}[width == 800])); err != nil {
					t.Fatal(err)
				}
				data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(*uiArtifactDir, fmt.Sprintf("postika-item-preferences-%d.png", width)), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		listing.MustElement("#language-profile").MustClick()
		listing.MustElement(`[data-profile-id="ar"]`).MustClick()
		awaitPage(listing, `() => document.documentElement.lang==='ar' && document.documentElement.dir==='rtl' && document.querySelector('.form-pane').getBoundingClientRect().left>=document.querySelector('.preview-pane').getBoundingClientRect().right-1 && document.querySelector('#listing-public-meetup').checked && document.querySelector('#listing-hide-friends').checked`)
		if *uiArtifactDir != "" {
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-item-preferences-rtl.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		listing.MustElement("#language-profile").MustClick()
		listing.MustElement(`[data-profile-id="en"]`).MustClick()
		awaitPage(listing, `() => document.documentElement.lang==='en' && document.documentElement.dir==='ltr'`)
		if _, err := listing.Eval(fmt.Sprintf(`() => {const bytes=Uint8Array.from(atob(%q),c=>c.charCodeAt(0)),transfer=new DataTransfer();for(let i=0;i<11;i++)transfer.items.add(new File([bytes],'listing-'+i+'.png',{type:'image/png',lastModified:12345}));const input=document.querySelector('#listing-photos');input.files=transfer.files;input.dispatchEvent(new Event('change',{bubbles:true}));}`, fixturePNG)); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelectorAll('.photo-tile').length===10 && !document.querySelector('.save-draft').disabled && document.querySelector('.preview-image')?.complete && document.querySelectorAll('.preview-thumbnails button').length===10`)
		listing.MustElement(`[aria-label="Remove listing-0.png"]`).MustClick()
		awaitPage(listing, `() => document.querySelectorAll('.photo-tile').length===9 && document.querySelectorAll('.preview-thumbnails button').length===9`)
		listing.MustElement(".next-photo").MustClick()
		awaitPage(listing, `() => document.querySelector('.preview-image').alt==='listing-2.png'`)
		awaitPage(listing, `() => [...document.querySelectorAll('.preview-thumbnails button')].every(b=>{const s=getComputedStyle(b.querySelector('img'));return b.getAttribute('aria-pressed')==='true' ? s.filter==='none' && s.opacity==='1' : s.filter.includes('blur') && Number(s.opacity)<1;})`)
		if _, err := listing.Eval(fmt.Sprintf(`() => {const d=new DataTransfer();d.items.add(new File([Uint8Array.from(atob(%q),c=>c.charCodeAt(0))],'dropped.png',{type:'image/png'}));const area=document.querySelector('.photo-upload');area.dispatchEvent(new DragEvent('dragover',{bubbles:true,cancelable:true,dataTransfer:d}));area.dispatchEvent(new DragEvent('drop',{bubbles:true,cancelable:true,dataTransfer:d}));}`, fixturePNG)); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelectorAll('.photo-tile').length===10 && !document.querySelector('.save-draft').disabled && !document.querySelector('.photo-upload.dragging')`)
		if _, err := listing.Eval(`() => document.querySelector('[aria-label="Remove dropped.png"]').click()`); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelectorAll('.photo-tile').length===9`)
		// Exercise actual mouse input, including click suppression and cancellation.
		if _, err := listing.Eval(`() => {document.querySelector('.form-scroll').scrollTop=0;window.listingOriginalURLs=[...document.querySelectorAll('.photo-select img')].map(i=>i.src);}`); err != nil {
			t.Fatal(err)
		}
		dragListingPhoto := func(from, to int) {
			t.Helper()
			sourceShape, err := listing.MustElement(fmt.Sprintf(".photo-tile:nth-child(%d) .photo-select img", from)).Shape()
			if err != nil {
				t.Fatal(err)
			}
			targetShape, err := listing.MustElement(fmt.Sprintf(".photo-tile:nth-child(%d)", to)).Shape()
			if err != nil {
				t.Fatal(err)
			}
			sourcePoint, targetPoint := sourceShape.OnePointInside(), targetShape.OnePointInside()
			targetPoint.X += 35
			if err := listing.Mouse.MoveTo(*sourcePoint); err != nil {
				t.Fatal(err)
			}
			if err := listing.Mouse.Down(proto.InputMouseButtonLeft, 1); err != nil {
				t.Fatal(err)
			}
			if err := listing.Mouse.MoveLinear(*targetPoint, 12); err != nil {
				t.Fatal(err)
			}
		}
		dragListingPhoto(1, 3)
		awaitPage(listing, `() => document.querySelector('.photo-select img').alt==='listing-1.png' && !!document.querySelector('.drop-after') && !!document.querySelector('.photo-drag-preview')`)
		if *uiArtifactDir != "" {
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-item-photo-reorder.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := listing.Mouse.Up(proto.InputMouseButtonLeft, 1); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => [...document.querySelectorAll('.photo-select img')].slice(0,3).map(i=>i.alt).join(',')==='listing-2.png,listing-3.png,listing-1.png' && document.querySelector('.preview-image').alt==='listing-2.png' && document.activeElement.querySelector('img')?.alt==='listing-1.png' && !document.querySelector('.drop-after,.photo-drag-preview') && [...document.querySelectorAll('.photo-select img')].every(i=>window.listingOriginalURLs.includes(i.src))`)
		dragListingPhoto(1, 4)
		awaitPage(listing, `() => !!document.querySelector('.photo-drag-preview')`)
		if _, err := listing.Eval(`() => window.dispatchEvent(new KeyboardEvent('keydown',{bubbles:true,key:'Escape'}))`); err != nil {
			t.Fatal(err)
		}
		if err := listing.Mouse.Up(proto.InputMouseButtonLeft, 1); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => !document.querySelector('.drag-source,.drop-after,.drop-before,.photo-drag-preview') && document.querySelector('.photo-select img').alt==='listing-2.png' && document.querySelector('.preview-image').alt==='listing-2.png'`)
		if _, err := listing.Eval(`() => {document.querySelector('.photo-select').dispatchEvent(new KeyboardEvent('keydown',{bubbles:true,cancelable:true,altKey:true,key:'ArrowRight'}));}`); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelector('.photo-select img').alt==='listing-3.png' && document.querySelector('.preview-image').alt==='listing-2.png' && document.activeElement.querySelector('img')?.alt==='listing-2.png'`)
		if _, err := listing.Eval(`() => {document.documentElement.dir='rtl';document.activeElement.dispatchEvent(new KeyboardEvent('keydown',{bubbles:true,cancelable:true,altKey:true,key:'ArrowRight'}));}`); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelector('.photo-select img').alt==='listing-2.png' && document.querySelector('.preview-image').alt==='listing-2.png'`)
		if _, err := listing.Eval(`() => {document.documentElement.dir='ltr';}`); err != nil {
			t.Fatal(err)
		}
		if *uiArtifactDir != "" {
			if err := listing.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: 1200, Height: 800, DeviceScaleFactor: 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := listing.Eval(`() => {document.querySelector('.form-scroll').scrollTop=document.querySelector('.form-scroll').scrollHeight;}`); err != nil {
				t.Fatal(err)
			}
			awaitPage(listing, `() => {const strip=document.querySelector('.preview-thumbnails'),buttons=strip.querySelectorAll('button'),first=buttons[0].getBoundingClientRect(),last=buttons[buttons.length-1].getBoundingClientRect(),bounds=strip.getBoundingClientRect();return Math.abs((first.left+last.right)-(bounds.left+bounds.right))<2;}`)
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-item-editor-details.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		listing.MustElement(".save-draft").MustClick()
		awaitPage(listing, `() => document.querySelector('.feedback[role=status]').textContent.trim()==='Draft saved.' && !document.querySelector('.save-draft').disabled`)
		listing.MustElement(`label[for="listing-hide-friends"]`).Timeout(5 * time.Second).MustClick()
		awaitPage(listing, `() => !document.querySelector('#listing-hide-friends').checked && document.querySelector('.feedback[role=status]').textContent.trim()===''`)
		if err := listing.Navigate(server.URL + "/?view=create-listing"); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => !!document.querySelector('#create-listing-items')`)
		listing.MustElement("#create-listing-items").MustClick()
		awaitPage(listing, `() => !document.querySelector('.save-draft').disabled && document.querySelector('#listing-title').value==='Desk lamp' && document.querySelector('#listing-category').textContent.trim()==='Furniture' && document.querySelector('#listing-condition').textContent.trim()==='Used - Good' && document.querySelectorAll('.photo-tile').length===9`)
		awaitPage(listing, `() => document.querySelector('#listing-location').value==='Nairobi, Kenya' && document.querySelector('.preview-location')?.textContent==='Nairobi, Kenya' && document.querySelectorAll('.preview-tags li').length===20 && document.querySelector('#listing-availability').textContent.trim()==='List as In Stock' && document.querySelector('.photo-select img').alt==='listing-2.png' && document.querySelectorAll('.tags-field li').length===20 && document.querySelector('#listing-public-meetup').checked && document.querySelector('#listing-door-pickup').checked && !document.querySelector('#listing-door-dropoff').checked && document.querySelector('#listing-promote').checked && document.querySelector('#listing-hide-friends').checked`)
		// Vehicle drafts share editor behavior, but stay separate from item data.
		listing.MustElement(".form-heading .previous").MustClick()
		listing.MustElement("#create-listing-vehicles").MustClick()
		awaitPage(listing, `() => document.querySelector('.listing-details')?.dataset.listingType==='vehicles' && !document.querySelector('.save-draft').disabled && document.querySelector('.photo-label').textContent.includes('/ 20') && !document.querySelector('#listing-title,#listing-category,#listing-condition,#listing-tags,#listing-hide-friends,#listing-public-meetup') && document.querySelector('#listing-make').value==='' && document.querySelectorAll('.photo-tile').length===0`)
		for _, width := range []int{1200, 800} {
			if err := listing.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: width, Height: 800, DeviceScaleFactor: 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := listing.Eval(fmt.Sprintf(`() => {document.documentElement.dataset.theme=%q;document.querySelector('.form-scroll').scrollTop=0}`, map[bool]string{true: "dark", false: "light"}[width == 800])); err != nil {
				t.Fatal(err)
			}
			awaitPage(listing, `() => {const pane=document.querySelector('.preview-pane').getBoundingClientRect(),form=document.querySelector('.form-pane').getBoundingClientRect();return pane.right<=innerWidth && form.width===360 && document.documentElement.scrollWidth<=innerWidth}`)
			if *uiArtifactDir != "" {
				data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(*uiArtifactDir, fmt.Sprintf("postika-vehicle-editor-%d.png", width)), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		listing.MustElement("#listing-vehicle-type").MustClick()
		awaitPage(listing, `() => [...document.querySelectorAll('#listing-vehicle-type-options [role=option]')].map(option=>option.textContent.trim()).join('|')==='Car/Truck|Motorcycle|Powersport|RV/Camper|Trailer|Boat|Commercial/Industrial|Other'`)
		if *uiArtifactDir != "" {
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-vehicle-type-options.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := listing.Keyboard.Type(input.Escape); err != nil {
			t.Fatal(err)
		}
		// Existing free-text makes migrate into the new make dropdown.
		listing.MustElement("#listing-make").MustInput("Toyota")
		listing.MustElement("#listing-vehicle-type").MustClick()
		listing.MustElement(`#listing-vehicle-type-options [data-value="car-truck"]`).MustClick()
		awaitPage(listing, `() => document.querySelector('#listing-vehicle-type').textContent.trim()==='Car/Truck' && !document.querySelector('#listing-vehicle-type-options')`)
		listing.MustElement("#listing-year").MustClick()
		awaitPage(listing, `() => {const menu=document.querySelector('#listing-year-options'), options=[...menu.querySelectorAll('[role=option]')];return options.length===127 && options.every((option,index)=>option.textContent.trim()===String(2027-index)) && !options.some(option=>option.getAttribute('aria-selected')==='true') && getComputedStyle(menu).opacity==='1'}`)
		if *uiArtifactDir != "" {
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-vehicle-year-options.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := listing.Keyboard.Type(input.End); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelector('#listing-year').getAttribute('aria-activedescendant')==='listing-year-option-126' && document.querySelector('#listing-year-options').scrollTop>0`)
		if err := listing.Keyboard.Type(input.Home); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => (() => {const menu=document.querySelector('#listing-year-options'),option=document.querySelector('#listing-year-option-0'),bounds=menu.getBoundingClientRect(),item=option.getBoundingClientRect();return document.querySelector('#listing-year').getAttribute('aria-activedescendant')==='listing-year-option-0' && item.top>=bounds.top && item.bottom<=bounds.bottom})()`)
		listing.MustElement(`#listing-year-options [data-value="2020"]`).MustClick()
		awaitPage(listing, `() => document.querySelector('#listing-year').textContent.trim()==='2020' && !document.querySelector('#listing-year-options')`)
		awaitPage(listing, `() => document.querySelector('#listing-make').matches('button[role=combobox]') && document.querySelector('#listing-make').textContent.trim()==='Toyota' && !!document.querySelector('#listing-mileage,#listing-body-style,#listing-exterior-color,#listing-interior-color,#listing-clean-title,#listing-vehicle-condition,#listing-fuel-type,#listing-transmission') && document.querySelector('#listing-transmission').textContent.trim()==='Automatic transmission' && !document.querySelector('#listing-clean-title').checked && !!document.querySelector('#listing-video')`)
		listing.MustElement("#listing-make").MustClick()
		awaitPage(listing, `() => document.querySelectorAll('#listing-make-options [role=option]').length===66 && [...document.querySelectorAll('#listing-make-options [role=option]')].map(option=>option.textContent.trim()).join('|')==="Acura|Alfa Romeo|Aston Martin|Audi|BMW|Bentley|Buick|CODA|Cadillac|Chevrolet|Chrysler|Daewoo|Daihatsu|Dodge|Eagle|Ferrari|Fiat|Fisker|Ford|Freightliner|GMC|Genesis|Geo|Honda|Hummer|Hyundai|Infiniti|Isuzu|Jaguar|Jeep|Kia|Lamborghini|Land Rover|Lexus|Lincoln|Lotus|Lucid|MINI|Maserati|Maybach|Mazda|Mclaren|Mercedes-Benz|Mercury|Mitsubishi|Nissan|Oldsmobile|Panoz|Plymouth|Polestar|Pontiac|Porsche|Ram|Rivian|Rolls-Royce|SRT|Saab|Saturn|Scion|Smart|Subaru|Suzuki|Tesla|Toyota|Volkswagen|Volvo" && getComputedStyle(document.querySelector('#listing-make-options')).opacity==='1'`)
		if *uiArtifactDir != "" {
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-vehicle-make-options.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		listing.MustElement(`#listing-make-options [data-value="Honda"]`).MustClick()
		awaitPage(listing, `() => document.querySelector('#listing-make').textContent.trim()==='Honda' && document.querySelector('#preview-item-title').textContent==='2020 Honda'`)
		listing.MustElement("#listing-make").MustClick()
		listing.MustElement(`#listing-make-options [data-value="Toyota"]`).MustClick()
		awaitPage(listing, `() => document.querySelector('#listing-make').textContent.trim()==='Toyota' && !document.querySelector('#listing-make-options')`)

		for _, width := range []int{1200, 800} {
			if err := listing.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: width, Height: 800, DeviceScaleFactor: 1}); err != nil {
				t.Fatal(err)
			}
			listing.MustEval(fmt.Sprintf(`() => {document.documentElement.dataset.theme=%q;document.querySelector('.form-scroll').scrollTop=0}`, map[bool]string{true: "dark", false: "light"}[width == 800]))
			if *uiArtifactDir != "" {
				data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(*uiArtifactDir, fmt.Sprintf("postika-car-truck-media-%d.png", width)), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		listing.MustElement(".form-heading .previous").MustClick()
		listing.MustElement("#create-listing-items").MustClick()
		awaitPage(listing, `() => document.querySelector('#listing-title')?.value==='Desk lamp' && document.querySelectorAll('.photo-tile').length===9`)
		listing.MustElement(".form-heading .previous").MustClick()
		listing.MustElement("#create-listing-vehicles").MustClick()
		awaitPage(listing, `() => document.querySelector('#listing-make')?.textContent.trim()==='Toyota' && document.querySelector('#listing-vehicle-type').textContent.trim()==='Car/Truck' && document.querySelector('#listing-year').textContent.trim()==='2020' && !document.querySelector('.save-draft').disabled && document.querySelectorAll('.photo-tile').length===0`)
		listing.MustElement("#listing-model").MustInput("Corolla")
		listing.MustElement("#listing-price").MustInput("1650000")
		listing.MustElement("#listing-description").MustInput("Well maintained, one owner.")
		listing.MustElement("#listing-mileage").MustInput("75000")
		listing.MustElement(`label:has(#listing-clean-title)`).MustClick()
		awaitPage(listing, `() => document.querySelector('.preview-attributes').textContent.includes('75000') && document.querySelector('.preview-attributes').textContent.includes('Automatic transmission') && document.querySelector('.preview-details').textContent.includes('This vehicle has a clean title.')`)
		for _, field := range []struct{ selector, labels, value, label string }{
			{"#listing-body-style", "Coupe|Truck|Sedan|Hatchback|SUV|Convertible|Wagon|Minivan|Small Car|Other", "sedan", "Sedan"},
			{"#listing-exterior-color", "Black|Blue|Brown|Gold|Green|Gray|Pink|Purple|Red|Silver|Orange|White|Yellow|Charcoal|Off white|Tan|Beige|Burgundy|Turquoise|Other", "red", "Red"},
			{"#listing-interior-color", "Black|Blue|Brown|Gold|Green|Gray|Pink|Purple|Red|Silver|Orange|White|Yellow|Charcoal|Off white|Tan|Beige|Burgundy|Turquoise|Other", "black", "Black"},
			{"#listing-vehicle-condition", "Excellent|Very good|Good|Fair|Poor", "very-good", "Very good"},
			{"#listing-fuel-type", "Diesel|Electric|Gasoline|Flex|Hybrid|Petrol|Plug-in hybrid|Other", "hybrid", "Hybrid"},
			{"#listing-transmission", "Manual transmission|Automatic transmission", "manual", "Manual transmission"},
		} {
			listing.MustElement(field.selector).MustClick()
			awaitPage(listing, fmt.Sprintf(`() => {const menu=document.querySelector(%q);return [...menu.querySelectorAll('[role=option]')].map(option=>option.textContent.trim()).join('|')===%q && getComputedStyle(menu).opacity==='1'}`, field.selector+"-options", field.labels))
			if *uiArtifactDir != "" {
				data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-"+strings.TrimPrefix(field.selector, "#listing-")+"-options.png"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			listing.MustElement(field.selector + `-options [data-value="` + field.value + `"]`).MustClick()
			awaitPage(listing, fmt.Sprintf(`() => document.querySelector(%q).textContent.trim()===%q && !document.querySelector(%q)`, field.selector, field.label, field.selector+"-options"))
		}
		awaitPage(listing, `() => {const details=document.querySelector('.preview-attributes').textContent;return ['Sedan','Red','Black','Very good','Hybrid','Manual transmission'].every(label=>details.includes(label))}`)

		awaitPage(listing, `() => document.querySelector('#preview-item-title').textContent==='2020 Toyota Corolla' && document.querySelector('.preview-price').textContent==='1650000' && document.querySelector('.preview-description').textContent==='Well maintained, one owner.'`)
		opensBeforeVehicle := locationOpens.Load()
		listing.MustElement("#listing-location").MustInput("Nairobi")
		awaitPage(listing, `() => !!document.querySelector('#listing-location-option-0')`)
		if err := listing.Keyboard.Type(input.Enter); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelector('.vehicle-location')?.textContent.includes('Nairobi, Kenya') && document.querySelector('#listing-location').getAttribute('aria-invalid')==='false'`)
		if locationOpens.Load() != opensBeforeVehicle {
			t.Fatal("vehicle search repeated Facebook setup instead of reusing the account session")
		}
		shortVideo, err := os.ReadFile("frontend/testdata/vehicle-short.webm")
		if err != nil {
			t.Fatal(err)
		}
		maxVideo, err := os.ReadFile("frontend/testdata/vehicle-max.webm")
		if err != nil {
			t.Fatal(err)
		}
		longVideo, err := os.ReadFile("frontend/testdata/vehicle-long.webm")
		if err != nil {
			t.Fatal(err)
		}
		chooseVideo := func(data []byte, name, mime string, drop bool) {
			t.Helper()
			if _, err := listing.Eval(fmt.Sprintf(`() => {const bytes=Uint8Array.from(atob(%q),c=>c.charCodeAt(0)),files=new DataTransfer();files.items.add(new File([bytes],%q,{type:%q,lastModified:12345}));if(%t){document.querySelector('.video-drop').dispatchEvent(new DragEvent('drop',{bubbles:true,cancelable:true,dataTransfer:files}));}else{const input=document.querySelector('#listing-video');input.files=files.files;input.dispatchEvent(new Event('change',{bubbles:true}));}}`, base64.StdEncoding.EncodeToString(data), name, mime, drop)); err != nil {
				t.Fatal(err)
			}
		}
		chooseVideo(shortVideo, "vehicle-short.webm", "video/webm", false)
		awaitPage(listing, `() => document.querySelector('.listing-video .file-name')?.textContent==='vehicle-short.webm' && !document.querySelector('.save-draft').disabled && document.querySelector('.preview-video')?.duration>0`)
		chooseVideo(maxVideo, "vehicle-max.webm", "video/webm", false)
		awaitPage(listing, `() => document.querySelector('.listing-video .file-name')?.textContent==='vehicle-max.webm' && !document.querySelector('.save-draft').disabled && document.querySelector('.preview-video')?.duration===60`)
		listing.MustEval(`async () => {await document.querySelector('.preview-video').play()}`)
		listing.MustElement(".form-heading .previous").MustClick()
		awaitPage(listing, `() => !!document.querySelector('#create-listing-vehicles') && [...document.querySelectorAll('.item-listing-editor video')].every(player=>player.paused)`)
		listing.MustElement("#create-listing-vehicles").MustClick()
		awaitPage(listing, `() => document.querySelector('.listing-video .file-name')?.textContent==='vehicle-max.webm'`)
		listing.MustEval(`() => {const source=document.querySelector('#listing-video'),files=new DataTransfer();for(let i=0;i<2;i++)files.items.add(new File(['invalid'],'extra-'+i+'.webm',{type:'video/webm'}));document.querySelector('.video-drop').dispatchEvent(new DragEvent('drop',{bubbles:true,cancelable:true,dataTransfer:files}));}`)
		awaitPage(listing, `() => !!document.querySelector('.listing-video [role=alert]') && !document.querySelector('.save-draft').disabled && document.querySelector('.listing-video .file-name')?.textContent==='vehicle-max.webm'`)

		for _, invalid := range []struct {
			data       []byte
			name, mime string
		}{{longVideo, "vehicle-long.webm", "video/webm"}, {[]byte("invalid-video"), "corrupt.webm", "video/webm"}, {shortVideo, "not-video.txt", "text/plain"}} {
			chooseVideo(invalid.data, invalid.name, invalid.mime, false)
			awaitPage(listing, `() => !!document.querySelector('.listing-video [role=alert]') && !document.querySelector('.save-draft').disabled && document.querySelector('.listing-video .file-name')?.textContent==='vehicle-max.webm'`)
		}
		listing.MustElement(".remove-video").MustClick()
		awaitPage(listing, `() => !document.querySelector('.listing-video video') && !document.querySelector('.preview-video')`)
		chooseVideo(shortVideo, "vehicle-short.webm", "video/webm", true)
		awaitPage(listing, `() => document.querySelector('.listing-video .file-name')?.textContent==='vehicle-short.webm' && !document.querySelector('.save-draft').disabled && !document.querySelector('.listing-video [role=alert]')`)
		if _, err := listing.Eval(fmt.Sprintf(`() => {const bytes=Uint8Array.from(atob(%q),c=>c.charCodeAt(0)),files=new DataTransfer();for(let i=0;i<21;i++)files.items.add(new File([bytes],'vehicle-'+i+'.png',{type:'image/png',lastModified:12345}));const input=document.querySelector('#listing-photos');input.files=files.files;input.dispatchEvent(new Event('change',{bubbles:true}));}`, fixturePNG)); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => document.querySelectorAll('.photo-tile').length===20 && !document.querySelector('.save-draft').disabled && document.querySelectorAll('.preview-thumbnails button').length===21 && !document.querySelector('.add-photo-tile')`)
		listing.MustElement(".video-thumbnail").MustClick()
		awaitPage(listing, `() => document.querySelector('.preview-video')?.duration===1 && !document.querySelector('.preview-image')`)
		listing.MustElement(".preview-thumbnails button:first-child").MustClick()
		awaitPage(listing, `() => !!document.querySelector('.preview-image') && !document.querySelector('.preview-video')`)
		listing.MustElement("#listing-vehicle-type").MustClick()
		listing.MustElement(`#listing-vehicle-type-options [data-value="boat"]`).MustClick()
		awaitPage(listing, `() => !document.querySelector('#listing-video,#listing-mileage,#listing-clean-title,#listing-transmission,.video-thumbnail') && document.querySelector('#listing-make').matches('input') && document.querySelector('#listing-make').value==='Toyota' && !document.querySelector('.preview-details').textContent.includes('75000')`)
		listing.MustElement("#listing-vehicle-type").MustClick()
		listing.MustElement(`#listing-vehicle-type-options [data-value="car-truck"]`).MustClick()
		awaitPage(listing, `() => document.querySelector('#listing-mileage')?.value==='75000' && document.querySelector('#listing-clean-title').checked && document.querySelector('.listing-video .file-name')?.textContent==='vehicle-short.webm'`)
		listing.MustElement(`label[for="listing-promote"]`).MustClick()
		listing.MustElement(".save-draft").MustClick()
		awaitPage(listing, `() => document.querySelector('.feedback[role=status]').textContent.trim()==='Draft saved.'`)
		if err := listing.Reload(); err != nil {
			t.Fatal(err)
		}
		awaitPage(listing, `() => !!document.querySelector('#create-listing-vehicles')`)
		listing.MustElement("#create-listing-vehicles").MustClick()
		awaitPage(listing, `() => !document.querySelector('.save-draft').disabled && document.querySelector('#listing-make').textContent.trim()==='Toyota' && document.querySelector('#listing-model').value==='Corolla' && document.querySelector('#listing-year').textContent.trim()==='2020' && document.querySelector('#listing-price').value==='1650000' && document.querySelectorAll('.photo-tile').length===20 && document.querySelector('#listing-location').value==='Nairobi, Kenya' && document.querySelector('#listing-promote').checked && document.querySelector('#listing-mileage').value==='75000' && document.querySelector('#listing-clean-title').checked && document.querySelector('.listing-video .file-name')?.textContent==='vehicle-short.webm' && document.querySelector('.listing-video video')?.duration===1 && document.querySelector('#listing-body-style').textContent.trim()==='Sedan' && document.querySelector('#listing-exterior-color').textContent.trim()==='Red' && document.querySelector('#listing-interior-color').textContent.trim()==='Black' && document.querySelector('#listing-vehicle-condition').textContent.trim()==='Very good' && document.querySelector('#listing-fuel-type').textContent.trim()==='Hybrid' && document.querySelector('#listing-transmission').textContent.trim()==='Manual transmission'`)
		if *uiArtifactDir != "" {
			listing.MustEval(`() => document.querySelector('.form-scroll').scrollTop=document.querySelector('.form-scroll').scrollHeight`)
			data, err := listing.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-vehicle-details.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		listing.MustElement(".form-heading .previous").MustClick()
		listing.MustElement("#create-listing-items").MustClick()
		awaitPage(listing, `() => document.querySelector('#listing-title')?.value==='Desk lamp' && document.querySelectorAll('.photo-tile').length===9`)
		listing.MustElement("#account-profile").MustClick()
		listing.MustElement(`[data-profile-id="` + business.ID + `"]`).MustClick()
		awaitPage(listing, `() => !!document.querySelector('#create-listing-items')`)
		listing.MustElement("#create-listing-items").MustClick()
		awaitPage(listing, `() => !document.querySelector('.save-draft').disabled && document.querySelector('#listing-title').value==='' && document.querySelectorAll('.photo-tile').length===0`)
		listing.MustElement("#listing-title").MustInput("Business listing")
		listing.MustElement(".save-draft").MustClick()
		awaitPage(listing, `() => document.querySelector('.feedback[role=status]').textContent.trim()==='Draft saved.'`)
		listing.MustElement(".form-heading .previous").MustClick()
		listing.MustElement("#create-listing-vehicles").MustClick()
		awaitPage(listing, `() => !document.querySelector('.save-draft').disabled && document.querySelector('#listing-make')?.value==='' && document.querySelectorAll('.photo-tile').length===0`)
		listing.MustElement("#listing-make").MustInput("Business vehicle")
		listing.MustElement(".save-draft").MustClick()
		awaitPage(listing, `() => document.querySelector('.feedback[role=status]').textContent.trim()==='Draft saved.'`)
		listing.MustElement("#account-profile").MustClick()
		listing.MustElement(`[data-delete-profile="` + business.ID + `"]`).MustClick()
		listing.MustElement("#delete-profile-dialog .delete-confirm").MustClick()
		awaitPage(listing, `() => !document.querySelector('#delete-profile-dialog') && !!document.querySelector('#create-listing-items')`)
		awaitPage(listing, fmt.Sprintf(`async () => {const db=await new Promise((resolve,reject)=>{const r=indexedDB.open('postika-marketplace-drafts',1);r.onsuccess=()=>resolve(r.result);r.onerror=reject;});const results=await Promise.all([%q,['vehicles',%q]].map(key=>new Promise((resolve,reject)=>{const r=db.transaction('items').objectStore('items').get(key);r.onsuccess=()=>resolve(r.result===undefined);r.onerror=reject;})));db.close();return results.every(Boolean);}`, business.ID, business.ID))
		listing.MustElement("#create-listing-items").MustClick()
		awaitPage(listing, `() => !document.querySelector('.save-draft').disabled && document.querySelector('#listing-title').value==='Desk lamp' && document.querySelectorAll('.photo-tile').length===9`)
		if err := listing.Close(); err != nil {
			t.Fatal(err)
		}
		if err := marketplace.Close(); err != nil {
			t.Fatal(err)
		}
		return
	}

	eval := func(script string) {
		t.Helper()
		if _, err := page.Eval(script); err != nil {
			t.Fatal(err)
		}
	}
	selectAccount := func(id string) {
		t.Helper()
		await(`() => !document.querySelector('#features-dialog')?.open && document.querySelector('[data-features-card]')?.getAttribute('aria-expanded')==='false'`)
		eval(`() => document.querySelector('#account-profile').click()`)
		await(`() => document.querySelector('[role=listbox]') !== null`)
		eval(fmt.Sprintf(`() => document.querySelector('[role=option][data-profile-id="%s"]').click()`, id))
		await(fmt.Sprintf(`() => document.querySelector('#account-profile').dataset.profileId===%q && !document.querySelector('#account-profile').disabled`, id))
	}
	await(`() => document.querySelector('#post-body[contenteditable=true]') !== null`)
	if len(viewOnly) > 0 && viewOnly[0] == "themes" {
		chooseTheme(page, "light")
		page.MustElement("[data-theme-picker]").MustClick()
		await(fmt.Sprintf(`() => document.querySelectorAll('[data-theme-id]').length===%d && document.activeElement.matches('dialog input')`, themeCount))
		eval(`() => document.querySelector('[data-theme-favorite="palette:catppuccin"]').click()`)
		await(`() => document.documentElement.dataset.theme==='light' && document.querySelector('[data-theme-favorite="palette:catppuccin"]').getAttribute('aria-pressed')==='true' && !!document.querySelector('dialog[open]')`)
		other := browser.MustPage(server.URL)
		awaitPage(other, `() => !!document.querySelector('[data-theme-picker]')`)
		other.MustElement("[data-theme-picker]").MustClick()
		awaitPage(other, `() => document.querySelector('[data-theme-favorite="palette:catppuccin"]')?.getAttribute('aria-pressed')==='true'`)
		page.MustActivate()
		eval(`() => document.querySelector('[data-theme-favorite="palette:catppuccin"]').click()`)
		awaitPage(other, `() => document.querySelector('[data-theme-favorite="palette:catppuccin"]')?.getAttribute('aria-pressed')==='false'`)
		eval(`() => document.querySelector('[data-theme-favorite="palette:catppuccin"]').click()`)
		page.MustReload()
		await(`() => !!document.querySelector('[data-theme-picker]')`)
		page.MustElement("[data-theme-picker]").MustClick()
		await(`() => document.querySelector('[data-theme-favorite="palette:catppuccin"]')?.getAttribute('aria-pressed')==='true'`)
		page.MustElement("[data-theme-favorites-view]").MustClick()
		await(`() => document.querySelectorAll('[data-theme-id]').length===1`)
		page.MustElement(`[data-theme-favorite="palette:catppuccin"]`).MustClick()
		await(`() => document.querySelectorAll('[data-theme-id]').length===0 && document.activeElement.matches('dialog input') && !!document.querySelector('.no-results')`)
		page.MustElement(".results-bar button").MustClick()
		eval(`() => {const c=document.querySelector('[data-theme-color]');c.value='green';c.dispatchEvent(new Event('change',{bubbles:true}));const m=document.querySelector('[data-theme-appearance]');m.value='light';m.dispatchEvent(new Event('change',{bubbles:true}));}`)
		page.MustElement("dialog input").MustInput("green ")
		await(`() => document.querySelectorAll('[data-theme-id]').length>=5 && document.querySelector('[data-theme-id="palette:colorhunt-green-meadow"]') && !document.querySelector('[data-theme-id="palette:colorhunt-green-pine"]')`)
		if err := page.Keyboard.Type(input.ArrowDown, input.End, input.Home); err != nil {
			t.Fatal(err)
		}
		await(`() => document.activeElement===document.querySelector('[data-theme-id]')`)
		if err := page.Keyboard.Type(input.Tab, input.Space); err != nil {
			t.Fatal(err)
		}
		await(`() => document.activeElement.matches('[data-theme-favorite][aria-pressed=true]') && document.documentElement.dataset.theme==='light' && !document.documentElement.dataset.palette`)
		eval(`() => {const s=document.querySelector('dialog input');s.focus();s.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',isComposing:true,bubbles:true}));}`)
		await(`() => !!document.querySelector('dialog[open]')`)
		if err := page.Keyboard.Type(input.Escape); err != nil {
			t.Fatal(err)
		}
		await(`() => !document.querySelector('dialog[open]') && document.activeElement.matches('[data-theme-picker]')`)
		page.MustElement("[data-theme-picker]").MustClick()
		page.MustElement(".results-bar button").MustClick()
		page.MustElement("dialog input").MustInput("catppuccin")
		if err := page.Keyboard.Type(input.Enter); err != nil {
			t.Fatal(err)
		}
		await(`() => !document.querySelector('dialog[open]') && document.documentElement.dataset.palette==='palette:catppuccin'`)
		page.MustElement("[data-theme-picker]").MustClick()
		eval(`() => {Storage.prototype.setItem=()=>{throw new Error('blocked')};document.querySelector('[data-theme-favorite="palette:catppuccin"]').click();window.dispatchEvent(new Event('focus'));}`)
		await(`() => document.querySelector('[data-theme-favorite="palette:catppuccin"]').getAttribute('aria-pressed')==='true'`)
		return
	}
	if pageFetchOnly {
		// An inactive account dialog must not process an unrelated submission.
		eval(`async () => {const form=document.querySelector('#add-account-form');if(form){const input=form.querySelector('input');input.value='Unintended account';input.dispatchEvent(new Event('input',{bubbles:true}));form.requestSubmit();}await new Promise(resolve=>setTimeout(resolve,400));}`)
		if list := m.GetProfiles(); len(list.Profiles) != 2 || list.Selected != "default" {
			t.Fatalf("inactive account form created or selected a profile: %+v", list)
		}
		await(`() => !document.querySelector('#add-account-form') && !document.querySelector('#account-name')`)
		// Page fetching validates inputs, keeps login/progress visible, renders
		// successful results outside the dialog, and retains the manual draft.
		page.MustElement("#post-body").MustInput("Keep this manual draft")
		page.MustElement(".facebook-page-option").MustClick()
		await(`() => document.querySelector('dialog[id^="facebook-page-dialog-"]')?.open`)
		page.MustElement(`input[type="url"]`).MustInput("https://example.test/page")
		eval(`() => { const f=document.querySelector('dialog[id^="facebook-page-dialog-"] form'); if(f.reportValidity()) throw new Error('External URL accepted'); }`)
		eval(`() => {localStorage.setItem('postika:language','he');window.dispatchEvent(new StorageEvent('storage',{key:'postika:language'}));}`)
		await(`() => document.documentElement.lang==='he'`)
		eval(`() => {const u=document.querySelector('dialog[open] input[type=url]'),n=document.querySelector('dialog[open] input[type=number]');n.value='-1';n.dispatchEvent(new Event('input',{bubbles:true}));u.checkValidity();n.checkValidity();}`)
		await(`() => document.querySelector('dialog[open] input[type=url]').validationMessage.startsWith('יש להזין כתובת של דף פייסבוק') && document.querySelector('dialog[open] input[type=number]').validationMessage==='יש להזין מספר שלם וחיובי של פוסטים לייבוא'`)
		page.MustElement(`dialog[open] input[type=number]`).MustSelectAllText().MustInput("1")
		await(`() => document.querySelector('dialog[open] input[type=number]').value==='1' && document.querySelector('dialog[open] input[type=number]').validity.valid`)
		eval(`() => {const n=document.querySelector('dialog[open] input[type=number]');n.value='1';n.dispatchEvent(new Event('input',{bubbles:true}));localStorage.setItem('postika:language','en');window.dispatchEvent(new StorageEvent('storage',{key:'postika:language'}));}`)
		await(`() => document.documentElement.lang==='en'`)
		eval(`() => { const e=document.querySelector('dialog[open] input[type="url"]'); e.value=''; e.dispatchEvent(new Event('input',{bubbles:true})); }`)
		page.MustElement(`dialog[open] input[type="url"]`).MustInput("https://web.facebook.com/swiftlineMotors")
		eval(`() => { const e=document.querySelector('dialog[open] input[type="number"]'); e.value='1'; e.dispatchEvent(new Event('input',{bubbles:true})); }`)
		page.MustElement(`dialog[open] input[type=number]`).MustFocus()
		if err := page.Keyboard.Type(input.ArrowUp); err != nil {
			t.Fatal(err)
		}
		await(`() => document.querySelector('dialog[open] input[type="number"]').value==='2'`)
		page.MustElement(`dialog[id^="facebook-page-dialog-"] button[type="submit"]`).MustClick()
		await(`() => document.querySelector('dialog[open] .fetch-status')?.innerText.includes('Finish signing in') && document.querySelector('dialog[open] button[type="submit"]').disabled && document.querySelector('dialog[open] input[type="url"]').matches(':disabled')`)
		pixel := "data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7"
		pageFetches.Store("default", FacebookPageFetchStatus{RunID: 1, State: "complete", Target: 2, Message: "Fetched 2 posts.", Posts: []FacebookPagePost{{ID: "first", Text: "First fetched post", Images: []string{pixel, pixel}}, {ID: "second", Text: "Second fetched post"}}})
		await(`() => !document.querySelector('dialog[id^="facebook-page-dialog-"]').open && document.querySelectorAll('.fetched-posts li').length===2 && document.querySelector('.fetched-posts').innerText.includes('First fetched post') && !document.querySelector('#post-body') && !document.querySelector('[data-file-drop-target]') && !document.querySelector('dialog .fetched-posts')`)
		await(`() => { const cards=[...document.querySelectorAll('.post-card.animate__slideInLeft')];return cards.length===2 && cards.every(card=>getComputedStyle(card).animationName==='slideInLeft') && getComputedStyle(cards[0]).animationDelay==='0s' && getComputedStyle(cards[1]).animationDelay==='0.08s'; }`)
		await(`() => !document.querySelector('.post-card.animate__slideInLeft')`)
		eval(`() => { const trigger=document.querySelector('.facebook-page-option'), cards=document.querySelector('.fetched-posts'); if(trigger.getBoundingClientRect().bottom >= cards.getBoundingClientRect().top) throw new Error('Cards should follow the fetch button'); }`)
		// New labels and backend progress update in retained UI on locale changes;
		// fetched post text and the supplied page URL stay untouched.
		eval(`() => {localStorage.setItem('postika:language','sw');window.dispatchEvent(new StorageEvent('storage',{key:'postika:language',newValue:'sw'}));}`)
		await(`() => document.documentElement.lang==='sw' && document.querySelector('.facebook-page-option').textContent.includes('Au bofya hapa') && document.querySelector('.fetched-heading h2').textContent.includes('Machapisho yaliyoletwa') && document.querySelector('.post-card .card-action').textContent==='Hariri' && document.querySelector('.post-card').getAttribute('aria-label')==='Chapisho 1' && document.querySelector('.post-text').textContent==='First fetched post'`)
		pageFetches.Store("default", FacebookPageFetchStatus{RunID: 1, State: "loading", Target: 2, Message: "Fetched 1 of 2 posts…", Posts: []FacebookPagePost{{ID: "first", Text: "First fetched post"}}})
		page.MustElement(".facebook-page-option").MustClick()
		await(`() => document.querySelector('dialog[id^="facebook-page-dialog-"]')?.open && document.querySelector('dialog[open] .fetch-status > p')?.textContent==='Yameletwa machapisho 1 kati ya 2…' && document.querySelector('dialog[id^="facebook-page-dialog-"] h2').textContent==='Leta machapisho kutoka ukurasa wa Facebook' && document.querySelector('dialog[open] button[type="submit"]').textContent==='Inaleta…' && document.querySelector('dialog[open] input[type="url"]').value==='https://web.facebook.com/swiftlineMotors'`)
		pageFetches.Store("default", FacebookPageFetchStatus{RunID: 1, State: "capturing", Target: 2, Message: "No photo query appeared after opening the image. Reloading the photo page to capture fresh values…"})
		await(`() => document.querySelector('dialog[open] .fetch-status > p')?.textContent==='Inapakia upya ukurasa wa picha…'`)
		eval(`() => {localStorage.setItem('postika:language','ar');window.dispatchEvent(new StorageEvent('storage',{key:'postika:language',newValue:'ar'}));}`)
		await(`() => document.documentElement.lang==='ar' && document.documentElement.dir==='rtl' && document.querySelector('dialog[open] .fetch-status > p')?.textContent==='جارٍ إعادة تحميل صفحة الصورة…' && document.querySelector('dialog[id^="facebook-page-dialog-"] h2').textContent==='جلب منشورات من صفحة فيسبوك' && document.querySelector('dialog[open] input[type="url"]').value==='https://web.facebook.com/swiftlineMotors' && document.querySelector('.post-text').textContent==='First fetched post'`)
		eval(`() => {localStorage.setItem('postika:language','he');window.dispatchEvent(new StorageEvent('storage',{key:'postika:language',newValue:'he'}));}`)
		await(`() => document.documentElement.lang==='he' && document.documentElement.dir==='rtl' && document.querySelector('dialog[open] .fetch-status > p')?.textContent==='דף התמונה נטען מחדש…' && document.querySelector('dialog[id^="facebook-page-dialog-"] h2').textContent==='ייבוא פוסטים מדף פייסבוק' && document.querySelector('.post-card .card-action').textContent==='עריכה' && document.querySelector('.post-card').getAttribute('aria-label')==='פוסט 1' && document.querySelector('dialog[open] input[type="url"]').value==='https://web.facebook.com/swiftlineMotors' && getComputedStyle(document.querySelector('dialog[open] input[type="url"]')).direction==='ltr' && document.querySelector('.post-text').textContent==='First fetched post'`)
		eval(`() => {const d=document.querySelector('dialog[id^="facebook-page-dialog-"]'),r=d.getBoundingClientRect();if(r.left<0 || r.right>innerWidth || d.scrollWidth>d.clientWidth)throw new Error('Localized dialog overflows');}`)
		page.MustElement(`dialog[id^="facebook-page-dialog-"] .action-button--secondary`).MustClick()
		await(`() => !document.querySelector('dialog[id^="facebook-page-dialog-"]').open`)
		eval(`() => {localStorage.setItem('postika:language','en');window.dispatchEvent(new StorageEvent('storage',{key:'postika:language',newValue:'en'}));}`)
		await(`() => document.documentElement.lang==='en' && document.documentElement.dir==='ltr' && document.querySelector('.post-card .card-action').textContent==='Edit' && document.querySelector('.fetched-posts').innerText.includes('Second fetched post')`)
		// Group-loading locks conflicting actions, while navigation and utilities remain usable.
		await(`() => !document.querySelector('button.next').disabled`)
		page.MustElement("button.next").MustClick()
		await(`() => document.querySelector('#step-heading')?.textContent==='Select groups'`)
		page.MustElement("button.load-groups").MustClick()
		await(`() => document.querySelector('.groups-list')?.getAttribute('aria-busy')==='true' && !document.querySelector('button.previous').disabled && document.querySelector('button.next').disabled && !document.querySelector('#account-profile').disabled && !document.querySelector('.menu-controls').disabled && [...document.querySelectorAll('.groups-toolbar button,.bulk-actions button')].every(b=>b.matches(':disabled')) && document.querySelector('#group-search').disabled && [...document.querySelectorAll('.groups-list input')].every(e=>e.disabled)`)
		eval(`() => {localStorage.setItem('postika:language','he');window.dispatchEvent(new StorageEvent('storage',{key:'postika:language'}));}`)
		await(`() => document.documentElement.lang==='he' && document.querySelector('.group-status')?.textContent==='נטענו 2 קבוצות…' && !document.querySelector('.group-status details')`)
		eval(`() => {localStorage.setItem('postika:language','en');window.dispatchEvent(new StorageEvent('storage',{key:'postika:language'}));}`)
		await(`() => document.documentElement.lang==='en'`)
		page.MustElement("[data-features-card]").MustClick()
		await(`() => document.querySelector('#features-dialog').open && !!document.querySelector('.usage-guide')`)
		page.MustElement("#features-dialog .close").MustClick()
		page.MustElement("button.previous").MustClick()
		await(`() => !!document.querySelector('.fetched-posts') && !document.querySelector('.click-confetti') && document.querySelector('.facebook-page-option').disabled && !document.querySelector('button.next').disabled`)
		page.MustElement("button.next").MustClick()
		await(`() => !!document.querySelector('.groups-toolbar') && document.querySelector('button.next').disabled`)
		selectAccount(business.ID)
		selectAccount("default")
		await(`() => !!document.querySelector('.groups-toolbar') && document.querySelector('button.next').disabled`)
		page.MustElement("button.previous").MustClick()
		fakeGroupsLoading.Store(false)
		await(`() => !document.querySelector('button.next').disabled`)
		page.MustElement("button.next").MustClick()
		await(`() => !document.querySelector('button.previous').disabled && !document.querySelector('.bulk-actions button').disabled`)
		page.MustElement(".bulk-actions button").MustClick()
		await(`() => document.querySelector('.selection-count').textContent.includes('2 selected') && !document.querySelector('button.next').disabled`)
		page.MustElement("button.next").MustClick()
		await(`() => document.querySelector('#step-heading')?.textContent==='Post or schedule' && [...document.querySelectorAll('.step-actions button')].filter(b=>['Post now','Schedule'].includes(b.textContent.trim())).length===2 && [...document.querySelectorAll('.step-actions button')].filter(b=>['Post now','Schedule'].includes(b.textContent.trim())).every(b=>!b.disabled)`)
		await(`() => {const review=document.querySelector('.queue-review');return review?.textContent.includes('Fetched posts') && review.textContent.includes('First fetched post') && review.textContent.includes('Second fetched post') && review.textContent.includes('2 selected');}`)
		eval(`() => [...document.querySelectorAll('.step-actions button')].find(b=>b.textContent.trim()==='Schedule').click()`)
		await(`() => !!document.querySelector('#schedule-form') && !document.querySelector('button[form="schedule-form"]').disabled`)
		page.MustElement(`button[form="schedule-form"]`).MustClick()
		await(`() => !document.querySelector('#schedule-form') && document.querySelector('.step-content').textContent.includes('Posting finished.')`)
		if _, ok := scheduledFacebookCards.Load().([]FacebookPagePost); !ok {
			t.Fatal("scheduled queue omitted fetched cards")
		}
		eval(`() => [...document.querySelectorAll('.step-actions button')].find(b=>b.textContent.trim()==='Post now').click()`)
		await(`() => !document.querySelector('.step-actions button.post').disabled && document.querySelector('.step-content').textContent.includes('Posting finished.')`)
		if _, ok := postedFacebookCards.Load().([]FacebookPagePost); !ok {
			t.Fatal("posting queue omitted fetched cards")
		}
		// A stopped result must stay translated with no English debug duplicate
		// while an existing status is switched through every offered language.
		stoppedFacebookPost.Store(true)
		page.MustElement("button.post").MustClick()
		await(`() => document.querySelector('.post-feedback')?.textContent==='Posting stopped.' && !document.querySelector('.post-feedback details')`)
		page.MustElement("#language-profile").MustClick()
		await(`() => document.querySelectorAll('#language-options [data-profile-id]').length===33`)
		localeCodes, err := page.Eval(`() => [...document.querySelectorAll('#language-options [data-profile-id]')].map(el=>el.dataset.profileId)`)
		if err != nil {
			t.Fatal(err)
		}
		eval(`() => document.querySelector('#language-profile').click()`)
		for _, code := range localeCodes.Value.Arr() {
			locale := code.Str()
			eval(fmt.Sprintf(`() => {localStorage.setItem('postika:language',%q);window.dispatchEvent(new StorageEvent('storage',{key:'postika:language'}));}`, locale))
			await(fmt.Sprintf(`() => document.documentElement.lang===%q && !document.querySelector('.post-feedback details') && document.querySelector('.post-feedback').textContent.trim().length>0 && (%q==='en' || !document.querySelector('.post-feedback').textContent.includes('Posting stopped.'))`, locale, locale))
		}
		eval(`() => {localStorage.setItem('postika:language','en');window.dispatchEvent(new StorageEvent('storage',{key:'postika:language'}));}`)
		await(`() => document.documentElement.lang==='en'`)
		stoppedFacebookPost.Store(false)
		page.MustElement("button.previous").MustClick()
		await(`() => document.querySelector('#step-heading')?.textContent==='Select groups'`)
		page.MustElement("button.previous").MustClick()
		await(`() => document.querySelectorAll('.fetched-posts li').length===2 && document.querySelector('.fetched-posts').innerText.includes('First fetched post') && document.querySelector('.fetched-posts').innerText.includes('Second fetched post') && !document.querySelector('button.next').disabled`)
		// Reopening a completed fetch lets the user fetch again; it does not
		// immediately close the dialog or reapply the old result.
		page.MustElement(".facebook-page-option").MustClick()
		await(`() => document.querySelector('dialog[id^="facebook-page-dialog-"]').open`)
		page.MustElement(`dialog[open] input[type="url"]`).MustInput("https://web.facebook.com/swiftlineMotors")
		eval(`() => { const e=document.querySelector('dialog[open] input[type="number"]');e.value='2';e.dispatchEvent(new Event('input',{bubbles:true})); }`)
		page.MustElement(`dialog[id^="facebook-page-dialog-"] button[type="submit"]`).MustClick()
		await(`() => document.querySelector('dialog[open] .fetch-status')?.innerText.includes('Finish signing in')`)
		pageFetches.Store("default", FacebookPageFetchStatus{RunID: 2, State: "error", Target: 2, Message: "Could not fetch the next page.", Posts: []FacebookPagePost{{ID: "partial", Text: "Partial result must not replace cards"}}})
		await(`() => document.querySelector('dialog[open] .fetch-status.error') && document.querySelector('dialog[id^="facebook-page-dialog-"]').open && document.querySelectorAll('.fetched-posts li').length===2 && !document.querySelector('.fetched-posts').innerText.includes('Partial result')`)
		page.MustElement(`dialog[id^="facebook-page-dialog-"] button[type="submit"]`).MustClick()
		await(`() => document.querySelector('dialog[open] .fetch-status')?.innerText.includes('Finish signing in')`)
		if err := page.Keyboard.Type(input.Escape); err != nil {
			t.Fatal(err)
		}
		await(`() => !document.querySelector('dialog[id^="facebook-page-dialog-"]').open && document.activeElement.matches('.facebook-page-option')`)
		if saved, _ := pageFetches.Load("default"); saved.(FacebookPageFetchStatus).State != "cancelled" || pageFetchStarts.Load() != 3 {
			t.Fatal("page fetch was not cancelled")
		}
		if list := m.GetProfiles(); len(list.Profiles) != 2 || list.Selected != "default" {
			t.Fatalf("page imports created or selected an account: %+v", list)
		}
		// Card edits commit on Save, Cancel discards pending changes, and
		// deletion commits directly without an Undo message.
		// A blank post anywhere in the import blocks the whole batch. Explain
		// which post needs text, and clear the blocker as edits repair the batch.
		for _, postNumber := range []int{2, 1} {
			page.MustElement(fmt.Sprintf(`[aria-label="Edit post %d"]`, postNumber)).MustClick()
			eval(`() => { const input=document.querySelector('.fetched-posts textarea'); input.value='  \n '; input.dispatchEvent(new Event('input',{bubbles:true})); document.querySelector('.fetched-posts button[type="submit"]').click(); }`)
			await(fmt.Sprintf(`() => document.querySelector('button.next').disabled && document.querySelector('button.next').getAttribute('aria-describedby')==='next-blocker' && document.querySelector('#next-blocker')?.textContent==='Add text to fetched post %d before posting'`, postNumber))
		}
		if *uiArtifactDir != "" {
			if err := os.MkdirAll(*uiArtifactDir, 0755); err != nil {
				t.Fatal(err)
			}
			data, err := page.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-import-next-blocker.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		for _, post := range []struct {
			number int
			text   string
		}{{1, "First fetched post"}, {2, "Second fetched post"}} {
			page.MustElement(fmt.Sprintf(`[aria-label="Edit post %d"]`, post.number)).MustClick()
			eval(fmt.Sprintf(`() => { const input=document.querySelector('.fetched-posts textarea'); input.value=%q; input.dispatchEvent(new Event('input',{bubbles:true})); document.querySelector('.fetched-posts button[type="submit"]').click(); }`, post.text))
			if post.number == 1 {
				await(`() => document.querySelector('button.next').disabled && document.querySelector('#next-blocker')?.textContent==='Add text to fetched post 2 before posting'`)
			}
		}
		await(`() => !document.querySelector('button.next').disabled && !document.querySelector('#next-blocker') && !document.querySelector('button.next').hasAttribute('aria-describedby')`)
		page.MustElement(`[aria-label="Edit post 1"]`).MustClick()
		await(`() => document.activeElement.matches('.fetched-posts textarea')`)
		eval(`() => { const input=document.querySelector('.fetched-posts textarea'); input.value='Edited fetched post'; input.dispatchEvent(new Event('input',{bubbles:true})); }`)
		page.MustElement(`[aria-label="Remove image 1 from post 1"]`).MustClick()
		page.MustElement(`.fetched-posts button[type="submit"]`).MustClick()
		await(`() => document.querySelector('.fetched-posts .post-text').textContent==='Edited fetched post' && document.querySelectorAll('.fetched-posts li:first-child img').length===1 && document.activeElement.matches('[aria-label="Edit post 1"]')`)
		page.MustElement(`[aria-label="Edit post 1"]`).MustClick()
		eval(`() => { const input=document.querySelector('.fetched-posts textarea'); input.value='Discard this edit'; input.dispatchEvent(new Event('input',{bubbles:true})); document.querySelector('.fetched-posts footer button[type="button"]').click(); }`)
		await(`() => !document.querySelector('.fetched-posts textarea') && document.querySelector('.fetched-posts .post-text').textContent==='Edited fetched post'`)
		page.MustElement(`[aria-label="Delete post 2"]`).MustClick()
		await(`() => { const card=document.querySelector('.post-card.animate__animated.animate__fadeOutLeft');return !!card && getComputedStyle(card).animationName==='fadeOutLeft' && card.querySelector('.delete').disabled && document.querySelectorAll('.fetched-posts li').length===2; }`)
		await(`() => document.querySelectorAll('.fetched-posts li').length===1 && !document.querySelector('.delete-feedback') && !document.querySelector('.facebook-source').textContent.includes('Post removed') && !document.querySelector('button.next').disabled`)

		await(`async () => { const db=await new Promise((resolve,reject)=>{const request=indexedDB.open('postika-account-drafts',2);request.onsuccess=()=>resolve(request.result);request.onerror=()=>reject(request.error)}); const draft=await new Promise(resolve=>{const request=db.transaction('drafts').objectStore('drafts').get('default');request.onsuccess=()=>resolve(request.result)});db.close();return draft?.fetchedPosts?.length===1 && draft.fetchedPosts[0].text==='Edited fetched post' && draft.fetchedPosts[0].images.length===1; }`)
		// Cards and mode are saved independently for the active account.
		selectAccount(business.ID)
		await(`() => document.querySelector('.account-workspace:not([hidden]) #post-body') && !document.querySelector('.account-workspace:not([hidden]) .fetched-posts')`)
		selectAccount("default")
		await(`() => document.querySelectorAll('.account-workspace:not([hidden]) .fetched-posts li').length===1 && document.querySelector('.account-workspace:not([hidden]) .post-text').textContent==='Edited fetched post'`)
		if err := (proto.EmulationSetEmulatedMedia{Features: []*proto.EmulationMediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}}).Call(page); err != nil {
			t.Fatal(err)
		}
		page.MustElement(`.account-workspace:not([hidden]) [aria-label="Delete post 1"]`).MustClick()
		await(`() => !document.querySelector('.account-workspace:not([hidden]) .fetched-section') && !!document.querySelector('.account-workspace:not([hidden]) #post-body') && !!document.querySelector('.account-workspace:not([hidden]) [data-file-drop-target]') && document.querySelector('.account-workspace:not([hidden]) [data-step-scroll]').scrollTop===0`)
		await(`() => document.querySelector('.account-workspace:not([hidden]) #post-body')?.innerText.includes('Keep this manual draft') && !document.querySelector('.delete-feedback') && document.querySelector('.account-workspace:not([hidden]) button.next').disabled`)

		// An old bridge response must not pin the toast offline after a new
		// network event and a later successful poll.
		service, _ := m.session("default")
		service.postMu.Lock()
		service.connectivityEnabled = true
		service.connectivity = ConnectivityStatus{Known: true, Online: false}
		service.connectivityWake = make(chan struct{}, 1)
		wake := service.connectivityWake
		service.postMu.Unlock()
		await(`() => !!document.querySelector('.connection-toast:not(.online)') && !document.querySelector('.connection-toast p')`)
		stallConnectivity.Store(true)
		select {
		case <-connectivityStarted:
		case <-time.After(3 * time.Second):
			t.Fatal("connectivity poll did not start")
		}
		eval(`() => window.dispatchEvent(new Event('online'))`)
		select {
		case <-wake:
		case <-time.After(time.Second):
			t.Fatal("network event did not request a fresh backend check")
		}
		eval(`() => {if(!document.querySelector('.connection-toast:not(.online)'))throw new Error('Browser online hint was trusted without verification')}`)
		service.postMu.Lock()
		service.connectivity.Online = true
		service.postMu.Unlock()
		await(`() => !!document.querySelector('.connection-toast.online') && !document.querySelector('.connection-toast p')`)
		releaseConnectivity.Do(func() { close(connectivityRelease) })
		eval(`async () => {await new Promise(r=>setTimeout(r,200));if(!document.querySelector('.connection-toast.online'))throw new Error('Stale poll restored the offline toast')}`)
		// A real active queue gets pause/recovery details; a manual pause is
		// retained when connectivity returns and changes without another outage.
		_, cancelPosting := testPostingContext(service)
		defer cancelPosting()
		service.postMu.Lock()
		service.connectivity.Online = false
		service.postMu.Unlock()
		await(`() => document.querySelector('.connection-toast:not(.online) p')?.textContent.includes('Your queue is paused')`)
		service.PausePosting()
		service.postMu.Lock()
		service.connectivity.Online = true
		service.postMu.Unlock()
		await(`() => document.querySelector('.connection-toast.online p')?.textContent==='Your queue is still manually paused.'`)
		service.ResumePosting()
		await(`() => document.querySelector('.connection-toast.online p')?.textContent==='Your queue will continue automatically.'`)

		return
	}
	// The feature card traps focus, scrolls independently, and returns focus on close.
	page.MustElement("[data-features-card]").MustClick()
	await(`() => document.querySelector('[data-features-card]').textContent.includes('How to use') && document.querySelector('#features-dialog').open && !!document.querySelector('.usage-guide')`)
	eval(`() => document.querySelector('.view-switch button:first-child').click()`)
	await(fmt.Sprintf(`() => {const d=document.querySelector('#features-dialog');return d.open && d.contains(document.activeElement) && d.querySelectorAll('section').length===6 && d.innerText.includes('33 languages · %d themes')}`, themeCount))
	if err := page.Keyboard.Type(input.Tab); err != nil {
		t.Fatal(err)
	}
	await(`() => document.activeElement.matches('.view-switch button[aria-pressed=true]')`)
	if err := page.Keyboard.Type(input.Tab, input.Enter); err != nil {
		t.Fatal(err)
	}
	await(`() => document.querySelector('#features-heading').textContent==='Features & How to Use' && [...document.querySelectorAll('.usage-guide section > h2')].map(h=>h.textContent).join('|')==='Create post|Select groups|Post or schedule' && document.querySelector('.usage-guide .introduction').textContent.includes('default account') && document.querySelector('.additional-accounts').textContent.includes('optional') && document.querySelector('.usage-guide').textContent.includes('both are required') && document.activeElement.matches('[data-usage-guide][aria-pressed=true]')`)
	if *uiArtifactDir != "" {
		data, err := page.Screenshot(false, &proto.PageCaptureScreenshot{})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-usage-guide.png"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := page.Keyboard.Type(input.Tab); err != nil {
		t.Fatal(err)
	}
	await(`() => document.activeElement.matches('#features-dialog .start-tour')`)
	if err := page.Keyboard.Type(input.Tab); err != nil {
		t.Fatal(err)
	}
	await(`() => document.activeElement.matches('#features-dialog .feature-content')`)
	if err := page.Keyboard.Type(input.End); err != nil {
		t.Fatal(err)
	}
	await(`() => {const c=document.querySelector('#features-dialog .feature-content');return c.scrollTop>0 && document.documentElement.scrollTop===0}`)
	page.MustElement(".view-switch button:first-child").MustClick()
	await(`() => document.querySelector('#features-heading').textContent==='Features & How to Use' && document.querySelector('#features-content').scrollTop===0 && document.querySelectorAll('#features-content section').length===6 && !document.querySelector('.usage-guide')`)
	if err := page.Keyboard.Type(input.Escape); err != nil {
		t.Fatal(err)
	}
	await(`() => !document.querySelector('#features-dialog').open && document.activeElement.matches('[data-features-card]') && document.querySelector('[data-features-card]').getAttribute('aria-expanded')==='false'`)
	page.MustElement("[data-features-card]").MustClick()
	await(`() => document.querySelector('#features-dialog .feature-content').scrollTop===0`)
	if *uiArtifactDir != "" {
		data, err := page.Screenshot(false, &proto.PageCaptureScreenshot{})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-features.png"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := page.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: 520, Height: 680, DeviceScaleFactor: 1}); err != nil {
		t.Fatal(err)
	}
	await(`() => {const d=document.querySelector('#features-dialog'),r=d.getBoundingClientRect(),c=d.querySelector('.feature-content');return r.left>=0 && r.right<=innerWidth && r.top>=0 && r.bottom<=innerHeight && c.scrollWidth<=c.clientWidth && c.scrollHeight>c.clientHeight}`)
	page.MustElement("[data-usage-guide]").MustClick()
	await(`() => {const c=document.querySelector('#features-content');return document.querySelector('.usage-guide') && c.scrollWidth<=c.clientWidth && c.scrollHeight>c.clientHeight}`)
	page.MustElement("#features-dialog .close").MustClick()
	await(`() => !document.querySelector('#features-dialog').open && document.activeElement.matches('[data-features-card]')`)
	if err := page.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: 1200, Height: 800, DeviceScaleFactor: 1}); err != nil {
		t.Fatal(err)
	}
	page.MustElement("[data-features-card]").MustClick()
	eval(`() => document.querySelector('#features-dialog').dispatchEvent(new MouseEvent('click',{bubbles:true,clientX:0,clientY:0}))`)
	await(`() => !document.querySelector('#features-dialog').open && document.activeElement.matches('[data-features-card]')`)
	// Follow the OS until the user chooses a theme, then persist that choice.
	setSystemTheme := func(mode string) {
		t.Helper()
		if err := (proto.EmulationSetEmulatedMedia{Features: []*proto.EmulationMediaFeature{{Name: "prefers-color-scheme", Value: mode}}}).Call(page); err != nil {
			t.Fatal(err)
		}
	}
	setSystemTheme("dark")
	await(`() => document.documentElement.dataset.theme==='dark' && localStorage.getItem('postika:theme')===null`)
	setSystemTheme("light")
	await(`() => document.documentElement.dataset.theme==='light' && document.querySelector('[data-theme-picker]') !== null && document.querySelector('[data-theme-toggle]') === null`)
	chooseTheme(page, "dark")
	await(`() => document.documentElement.dataset.theme==='dark' && localStorage.getItem('postika:theme')==='dark' && document.querySelector('[data-theme-picker]') !== null`)
	setSystemTheme("dark")
	setSystemTheme("light")
	await(`async () => {await new Promise(r=>setTimeout(r,50));return document.documentElement.dataset.theme==='dark'}`)
	// The editor remains readable, and the teal frame stays inside the viewport.
	await(`() => {const luminance=value=>{const c=value.match(/[\d.]+/g).slice(0,3).map(v=>{v=Number(v)/255;return v<=.04045?v/12.92:((v+.055)/1.055)**2.4});return c[0]*.2126+c[1]*.7152+c[2]*.0722},fg=luminance(getComputedStyle(document.querySelector('#post-body')).color),bg=luminance(getComputedStyle(document.querySelector('.editor')).backgroundColor),frame=getComputedStyle(document.querySelector('.workspace'));return (Math.max(fg,bg)+.05)/(Math.min(fg,bg)+.05)>=4.5 && frame.borderTopWidth==='2px' && frame.borderTopStyle==='solid' && document.documentElement.scrollWidth<=innerWidth && document.documentElement.scrollHeight<=innerHeight}`)
	assertWindowScrollContained(t, page, ".account-workspace:not([hidden]) .app-shell main", ".top-bar")
	// Custom titlebar controls call the current native window and keep restore state.
	await(`() => document.querySelector('[aria-label="Maximize window"]') !== null`)
	eval(`() => document.querySelector('[aria-label="Maximize window"]').click()`)
	await(`() => document.querySelector('[aria-label="Restore window"]') !== null`)
	if !maximised.Load() {
		t.Fatal("maximize did not reach native window API")
	}
	eval(`() => document.querySelector('.drag-area').dispatchEvent(new MouseEvent('dblclick',{bubbles:true}))`)
	await(`() => document.querySelector('[aria-label="Maximize window"]') !== null`)
	if maximised.Load() {
		t.Fatal("titlebar double click did not restore window")
	}
	eval(`() => document.querySelector('[aria-label="Minimize window"]').click()`)
	await(`() => !document.querySelector('[aria-label="Minimize window"]').disabled`)
	if !minimised.Load() {
		t.Fatal("minimize did not reach native window API")
	}
	await(`() => getComputedStyle(document.querySelector('.drag-area')).getPropertyValue('--wails-draggable').trim()==='drag' && getComputedStyle(document.querySelector('#account-profile')).getPropertyValue('--wails-draggable').trim()==='no-drag'`)
	if *uiArtifactDir != "" {
		data, err := page.Screenshot(false, &proto.PageCaptureScreenshot{})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-header.png"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Keyboard navigation previews an account without switching until confirmed.
	eval(`() => document.querySelector('#account-profile').focus()`)
	if err := page.Keyboard.Type(input.Space); err != nil {
		t.Fatal(err)
	}
	await(`() => document.querySelector('#account-profile').getAttribute('aria-expanded')==='true' && document.activeElement?.id==='account-search'`)
	if err := page.Keyboard.Type(input.ArrowDown); err != nil {
		t.Fatal(err)
	}
	await(fmt.Sprintf(`() => document.querySelector('#account-search').getAttribute('aria-activedescendant')==='account-option-%s' && document.querySelector('#account-profile').dataset.profileId==='default'`, business.ID))
	if err := page.Keyboard.Type(input.Escape); err != nil {
		t.Fatal(err)
	}
	await(`() => document.querySelector('[role=listbox]')===null && document.activeElement?.id==='account-profile'`)
	eval(`() => document.querySelector('#account-profile').click()`)
	await(`() => document.querySelector('[role=listbox]') !== null`)
	page.MustElement("#account-search").MustInput("business")
	await(`() => document.querySelectorAll('[role=option]').length===1 && document.querySelector('[role=option]').textContent.trim()==='Business'`)
	page.MustElement("#account-search").MustSelectAllText().MustInput("missing account")
	await(`() => document.querySelectorAll('[role=option]').length===0 && document.querySelector('.no-results')?.textContent.includes('No accounts found')`)
	eval(`() => document.querySelector('[aria-label="Clear account search"]').click()`)
	await(`() => document.querySelectorAll('[role=option]').length===2 && document.activeElement?.id==='account-search'`)
	if err := page.Keyboard.Type(input.Tab); err != nil {
		t.Fatal(err)
	}
	await(`() => document.activeElement?.matches('[data-add-account]') && document.querySelector('[role=listbox]')!==null`)
	if err := page.Keyboard.Type(input.Tab); err != nil {
		t.Fatal(err)
	}
	await(`() => document.querySelector('[role=listbox]')===null && document.activeElement?.textContent==='Updates'`)
	if err := page.Keyboard.Type(input.Tab); err != nil {
		t.Fatal(err)
	}
	await(`() => document.querySelector('[role=listbox]')===null && document.activeElement.matches('[data-features-card]')`)
	if err := page.Keyboard.Type(input.Tab); err != nil {
		t.Fatal(err)
	}
	await(`() => document.querySelector('[role=listbox]')===null && document.activeElement.matches('[data-guide-trigger]')`)
	if err := page.Keyboard.Type(input.Tab); err != nil {
		t.Fatal(err)
	}
	await(`() => document.querySelector('[role=listbox]')===null && document.activeElement?.textContent==='Add account'`)
	page.MustElement("#post-body").MustInput("Personal draft")
	// Use an actual disk-backed File, then delete its source before relaunch.
	originalImagePath := filepath.Join(t.TempDir(), "personal.png")
	imageData, err := base64.StdEncoding.DecodeString(fixturePNG)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(originalImagePath, imageData, 0600); err != nil {
		t.Fatal(err)
	}
	page.MustElement(".file-input").MustSetFiles(originalImagePath)
	await(`() => document.querySelectorAll('.previews .thumbnail').length===1 && !document.querySelector('button.next').disabled`)
	page.MustElement("button.next").MustClick()
	await(`() => document.querySelector('.groups-list')?.textContent.includes('Personal group')`)
	eval(`() => document.querySelector(".groups-list input").click()`)
	eval(`() => document.querySelector('#account-profile').focus()`)
	if err := page.Keyboard.Type(input.ArrowDown); err != nil {
		t.Fatal(err)
	}
	await(`() => document.querySelector('[role=listbox]') !== null`)
	if err := page.Keyboard.Type(input.End, input.Enter); err != nil {
		t.Fatal(err)
	}
	await(fmt.Sprintf(`() => document.querySelector('#account-profile').dataset.profileId===%q && !document.querySelector('#account-profile').disabled && document.querySelector('[role=listbox]')===null`, business.ID))
	await(`() => document.querySelector('#post-body')?.textContent==='' && document.querySelectorAll('.previews .thumbnail').length===0`)
	await(`() => ![...document.querySelectorAll('.app-menu button')].some(b=>b.textContent==='Settings')`)
	await(`() => !document.querySelector('.profile-error')`)
	eval(`() => [...document.querySelectorAll('.app-menu button')].find(b=>b.textContent==='Posting logs').click()`)
	await(`() => !document.querySelector('.profile-error')`)
	page.MustElement("#post-body").MustInput("Business draft")
	// A native file import completing after a switch must go to its original draft.
	eval(fmt.Sprintf(`() => window._wails.dispatchWailsEvent({name:'postika:images-dropped',data:{target:'post-images',profileID:'default',images:[{name:'late.png',type:'image/png',data:%q,lastModified:12345}],errors:[]}})`, fixturePNG))
	await(`() => document.querySelectorAll('.previews .thumbnail').length===0`)
	selectAccount("default")
	await(`() => document.querySelector('.groups-list input')?.checked===true && document.querySelector('.groups-list').textContent.includes('Personal group')`)
	page.MustElement("button.previous").MustClick()
	await(`() => document.querySelector('#post-body')?.textContent==='Personal draft' && document.querySelectorAll('.previews .thumbnail').length===2`)
	// Reload the app after deleting the original to verify independent image bytes.
	eval(`async () => { const db=await new Promise((resolve,reject)=>{const r=indexedDB.open('postika-account-drafts',2);r.onsuccess=()=>resolve(r.result);r.onerror=()=>reject(r.error);});const tx=db.transaction('drafts','readonly');const draft=await new Promise((resolve,reject)=>{const r=tx.objectStore('drafts').get('default');r.onsuccess=()=>resolve(r.result);r.onerror=()=>reject(r.error);});if(draft.schema!==2 || draft.images.length!==2 || draft.images.some(i=>!i.key || 'file' in i)) throw new Error('Draft image bytes not saved');for(const image of draft.images){const data=await new Promise(r=>{const q=db.transaction('images').objectStore('images').get(image.key);q.onsuccess=()=>r(q.result)});if(!(data instanceof ArrayBuffer)||!data.byteLength)throw new Error('Missing independent image bytes');} }`)
	if err := os.Remove(originalImagePath); err != nil {
		t.Fatal(err)
	}
	if err := page.Reload(); err != nil {
		t.Fatal(err)
	}
	await(`() => document.querySelector('#post-body')?.textContent==='Personal draft' && document.querySelectorAll('.previews .thumbnail').length===2`)
	page.MustElement("button.next").MustClick()
	await(`() => document.querySelector('.groups-list input')?.checked===true`)
	page.MustElement("button.next").MustClick()
	await(`() => document.querySelector('.step-actions .post') && !document.querySelector('.step-actions .post').disabled`)
	if id, _ := auxiliaryProfile.Load().(string); id != business.ID {
		t.Fatalf("header menus opened the wrong account: %q", id)
	}
	page.MustElement(".step-actions .post").MustClick()
	await(`() => document.querySelector('.post-feedback')?.textContent.includes('Posting finished.') || document.body.innerText.includes('Posting finished.')`)
	if uploads, ok := uploadedImages.Load().([]PostUpload); !ok || len(uploads) != 2 || uploads[0].Name != "personal.png" || uploads[0].Data != fixturePNG || uploads[1].Data != fixturePNG {
		t.Fatalf("restored attachments did not reach posting intact: %#v", uploads)
	}
	page.MustElement("button.previous").MustClick()
	page.MustElement("button.previous").MustClick()
	await(`() => document.querySelector('#post-body')?.textContent==='Personal draft'`)
	// Migrate one readable legacy File and retain an unreadable one in place.
	eval(`async () => {const db=await new Promise(r=>{const q=indexedDB.open('postika-account-drafts',2);q.onsuccess=()=>r(q.result)});let saved;while(!saved || saved.currentStep!==0){saved=await new Promise(r=>{const q=db.transaction('drafts').objectStore('drafts').get('default');q.onsuccess=()=>r(q.result)});await new Promise(r=>setTimeout(r,10));}delete saved.schema;saved.images=await Promise.all(saved.images.map(async(i,index)=>{const data=await new Promise(r=>{const q=db.transaction('images').objectStore('images').get(i.key);q.onsuccess=()=>r(q.result)});return {id:i.id,file:new File([data],index?'legacy-unavailable.png':i.name,{type:i.type,lastModified:i.lastModified})};}));saved.currentStep=2;await new Promise((resolve,reject)=>{const tx=db.transaction('drafts','readwrite');tx.objectStore('drafts').put(saved,'default');tx.oncomplete=resolve;tx.onerror=reject;});}`)
	removeHook, err := page.EvalOnNewDocument(`{const original=File.prototype.arrayBuffer;window.originalFileRead=original;File.prototype.arrayBuffer=function(){return this.name==='legacy-unavailable.png'?Promise.reject(new DOMException('Unavailable legacy backing file','NotReadableError')):original.call(this);};}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := page.Reload(); err != nil {
		t.Fatal(err)
	}
	await(`() => document.querySelector('#post-body')?.textContent==='Personal draft' && document.querySelectorAll('.previews .thumbnail').length===2 && document.querySelector('.unavailable-image')?.textContent.includes('legacy-unavailable.png') && document.querySelector('button.next')?.disabled===true && document.querySelector('.previews img')?.complete`)
	if err := removeHook(); err != nil {
		t.Fatal(err)
	}
	eval(`() => {File.prototype.arrayBuffer=window.originalFileRead;}`)
	// Re-selecting the missing filename repairs that slot without duplicating it.
	eval(fmt.Sprintf(`() => {const bytes=Uint8Array.from(atob(%q),c=>c.charCodeAt(0)),transfer=new DataTransfer();transfer.items.add(new File([bytes],'legacy-unavailable.png',{type:'image/png'}));const input=document.querySelector('.file-input');input.files=transfer.files;input.dispatchEvent(new Event('change',{bubbles:true}));}`, fixturePNG))
	await(`() => !document.querySelector('.unavailable-image') && document.querySelectorAll('.previews .thumbnail').length===2 && !document.querySelector('button.next').disabled`)

	selectAccount(business.ID)
	await(`() => document.querySelector('#post-body')?.textContent==='Business draft' && document.querySelectorAll('.previews .thumbnail').length===0`)
	// Locale changes update existing workspaces and retained windows without remounts.
	changeLanguage := func(code string) {
		t.Helper()
		eval(`() => document.querySelector('#language-profile').click()`)
		await(`() => document.querySelector('#language-options [role=option]') !== null`)
		eval(fmt.Sprintf(`() => document.querySelector('#language-options [data-profile-id="%s"]').click()`, code))
		await(fmt.Sprintf(`() => document.documentElement.lang===%q && !document.querySelector('#language-profile').disabled`, code))
	}
	// Descriptions, editor help, counts, and all three stages must translate too.
	changeLanguage("id")
	page.MustElement("[data-features-card]").MustClick()
	eval(`() => document.querySelector('.view-switch button:first-child').click()`)
	await(fmt.Sprintf(`() => document.querySelector('#features-heading').textContent==='Fitur & Cara Menggunakan' && document.querySelector('#features-dialog').innerText.includes('33 bahasa · %d tema') && getComputedStyle(document.querySelector('#features-dialog')).backgroundColor===getComputedStyle(document.querySelector('.top-bar')).backgroundColor`, themeCount))
	page.MustElement("[data-usage-guide]").MustClick()
	await(`() => document.querySelector('#features-heading').textContent==='Fitur & Cara Menggunakan' && document.querySelector('.usage-guide').textContent.includes('keduanya wajib') && !document.querySelector('.usage-guide').textContent.includes('Write your message') && document.querySelector('#post-body').textContent==='Business draft'`)
	page.MustElement("#features-dialog .close").MustClick()
	await(`() => !document.querySelector('#features-dialog').open`)
	await(`() => document.querySelector('.eyebrow')?.textContent==='LANGKAH 1 DARI 3' && document.querySelector('.editor-footer')?.textContent.includes('karakter') && document.querySelector('.editor-footer')?.textContent.includes('Mendukung pintasan Markdown') && document.body.innerText.includes('Tulis postingan Anda dan tambahkan gambar') && document.body.innerText.includes('Mulai dengan pesan Anda.') && document.querySelector('[aria-label="Tebal"]') !== null && document.querySelector('#image-formats')?.textContent.includes('Pilih beberapa gambar')`)
	selectAccount("default")
	eval(`() => document.querySelector('.account-workspace:not([hidden]) .next').click()`)
	await(`() => document.querySelector('#group-search')?.placeholder==='Cari grup…' && document.querySelector('.selection-count')?.textContent.includes('dipilih')`)
	eval(`() => document.querySelector('.account-workspace:not([hidden]) .next').click()`)
	await(`() => document.querySelector('#step-heading')?.textContent==='Posting atau jadwalkan' && document.querySelector('.account-context') === null && document.body.innerText.includes('Jeda antarpostingan') && document.body.innerText.includes('Kirim sekarang') && document.querySelector('[aria-label="Minimum (detik)"]') !== null`)
	// Scheduling and selected calendar days use the same dark palette.
	eval(`() => [...document.querySelectorAll('.account-workspace:not([hidden]) .step-actions button')].find(b=>b.textContent==='Jadwalkan').click()`)
	await(`() => document.querySelector('.date-time-picker') && document.documentElement.dataset.theme==='dark' && getComputedStyle(document.querySelector('.date-time-picker')).backgroundColor===getComputedStyle(document.querySelector('.option-card')).backgroundColor && getComputedStyle(document.querySelector('.calendar .selected')).color!==getComputedStyle(document.querySelector('.calendar .selected')).backgroundColor`)
	if *uiArtifactDir != "" {
		data, err := page.Screenshot(false, &proto.PageCaptureScreenshot{})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-schedule-dark.png"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	eval(`() => document.querySelector('.account-workspace:not([hidden]) .previous').click()`)
	eval(`() => document.querySelector('.account-workspace:not([hidden]) .previous').click()`)
	eval(`() => document.querySelector('.account-workspace:not([hidden]) .previous').click()`)
	await(`() => document.querySelector('#post-body')?.textContent==='Personal draft'`)
	selectAccount(business.ID)
	changeLanguage("sw")
	await(`() => document.querySelector('#step-heading')?.textContent==='Tengeneza chapisho' && document.querySelector('#post-body')?.textContent==='Business draft'`)
	// Auxiliary titlebars share the controls and localize the default account.
	for _, view := range []struct{ query, title, screenshot string }{{"posting-logs", "Kumbukumbu za uchapishaji", "postika-logs-titlebar.png"}} {
		auxURL := server.URL + "/?view=" + view.query + "&profile=default&account=Default%20profile"
		aux, err := browser.Page(proto.TargetCreateTarget{URL: auxURL})
		if err != nil {
			t.Fatal(err)
		}
		if err := aux.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: 760, Height: 760, DeviceScaleFactor: 1}); err != nil {
			t.Fatal(err)
		}
		awaitPage(aux, `() => (document.querySelector('.window-account')?.textContent==='Wasifu chaguomsingi' || document.querySelector('.window-profile .account-name')?.textContent==='Wasifu chaguomsingi') && document.querySelectorAll('.window-controls button').length===3 && getComputedStyle(document.querySelector('.window-caption')).getPropertyValue('--wails-draggable').trim()==='drag' && !document.querySelector('.window-controls [title]') && document.title.includes('Wasifu chaguomsingi')`)
		awaitPage(aux, `() => document.documentElement.dataset.theme==='dark' && getComputedStyle(document.querySelector('.auxiliary-window')).borderTopWidth==='2px' && document.documentElement.scrollWidth<=innerWidth && document.documentElement.scrollHeight<=innerHeight`)
		if view.query == "posting-logs" {
			chooseTheme(aux, "light")
			await(`() => document.documentElement.dataset.theme==='light'`)
			chooseTheme(aux, "dark")
			await(`() => document.documentElement.dataset.theme==='dark'`)
		}
		aux.MustElement(".window-controls button:nth-child(1)").MustClick()
		awaitPage(aux, `() => !document.querySelector('.window-controls button').disabled`)
		aux.MustElement(".window-controls button:nth-child(2)").MustClick()
		awaitPage(aux, `() => document.querySelector('.window-controls .restore') !== null`)
		aux.MustEval(`() => document.querySelector('.window-caption').dispatchEvent(new MouseEvent('dblclick',{bubbles:true}))`)
		awaitPage(aux, `() => document.querySelector('.window-controls .restore') === null && !document.querySelector('.window-controls button').disabled`)
		if *uiArtifactDir != "" {
			data, err := aux.Screenshot(false, &proto.PageCaptureScreenshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*uiArtifactDir, view.screenshot), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		aux.MustElement(".window-controls button:nth-child(3)").MustClick()
		awaitPage(aux, `() => !document.querySelector('.window-controls button').disabled`)
		for _, method := range []int{17, 39, 2, 34} {
			if _, ok := windowActions.Load(fmt.Sprintf("%s#%d", auxURL, method)); !ok {
				t.Fatalf("auxiliary %s action %d did not reach its own window", view.query, method)
			}
		}
		if title, ok := nativeTitles.Load(auxURL); !ok || !strings.Contains(title.(string), "Wasifu chaguomsingi") || !strings.Contains(title.(string), view.title) {
			t.Fatalf("untranslated native %s title: %v", view.query, title)
		}
		if view.query == "posting-logs" {
			// Imported themes share the existing persistence and cross-window sync.
			aux.MustElement("[data-theme-picker]").MustClick()
			awaitPage(aux, fmt.Sprintf(`() => document.querySelectorAll('#theme-options [data-theme-id]').length===%d && document.activeElement.matches('dialog[open] input')`, themeCount))
			aux.MustElement("dialog[open] input").MustInput("no-theme-matches-this")
			awaitPage(aux, `() => document.querySelectorAll('#theme-options [data-theme-id]').length===0 && document.querySelector('.no-results')!==null`)
			aux.MustEval(`() => document.querySelector('dialog[open] input').focus()`)
			if err := aux.Keyboard.Type(input.Escape); err != nil {
				t.Fatal(err)
			}
			awaitPage(aux, `() => !document.querySelector('dialog').open && document.activeElement.matches('[data-theme-picker]') && !document.documentElement.dataset.palette`)
			aux.MustElement("[data-theme-picker]").MustClick()
			aux.MustElement("dialog[open] input").MustInput("CATPPUCCIN")
			awaitPage(aux, `() => document.querySelectorAll('#theme-options [data-theme-id]').length===1`)
			if err := aux.Keyboard.Type(input.Enter); err != nil {
				t.Fatal(err)
			}
			awaitPage(aux, `() => !document.querySelector('dialog').open && document.documentElement.dataset.palette==='palette:catppuccin' && getComputedStyle(document.documentElement).backgroundColor==='rgb(30, 30, 46)' && localStorage.getItem('postika:theme')==='palette:catppuccin'`)
			await(`() => document.documentElement.dataset.palette==='palette:catppuccin' && document.querySelector('#post-body')?.textContent==='Business draft'`)
			if err := aux.Reload(); err != nil {
				t.Fatal(err)
			}
			awaitPage(aux, `() => document.documentElement.dataset.palette==='palette:catppuccin' && document.querySelector('[data-theme-picker]')!==null`)
			aux.MustElement("[data-theme-picker]").MustClick()
			awaitPage(aux, `() => document.querySelector('[data-theme-id="palette:catppuccin"]').getAttribute('aria-pressed')==='true'`)
			// Favorite controls never select a theme, persist, and sync across windows.
			aux.MustElement(`[data-theme-favorite="palette:catppuccin"]`).MustClick()
			awaitPage(aux, `() => JSON.parse(localStorage.getItem('postika:theme-favorites')).includes('palette:catppuccin') && document.documentElement.dataset.palette==='palette:catppuccin' && !!document.querySelector('dialog[open]')`)
			page.MustActivate()
			if err := page.MustElement("[data-theme-picker]").Timeout(5*time.Second).Click(proto.InputMouseButtonLeft, 1); err != nil {
				snapshot, _ := page.Eval(`() => ({dialogs:[...document.querySelectorAll('dialog[open]')].map(d=>d.id),active:document.activeElement?.outerHTML,text:document.body.innerText.slice(0,800)})`)
				t.Fatalf("main theme picker could not be clicked: %v, %v", err, snapshot)
			}
			await(`() => document.querySelector('[data-theme-favorite="palette:catppuccin"]')?.getAttribute('aria-pressed')==='true'`)
			page.MustEval(`() => document.querySelector('dialog[open]').close()`)
			aux.MustActivate()
			aux.MustElement("[data-theme-favorites-view]").MustClick()
			awaitPage(aux, `() => document.querySelectorAll('#theme-options [data-theme-id]').length===1`)
			if err := aux.Reload(); err != nil {
				t.Fatal(err)
			}
			awaitPage(aux, `() => document.querySelector('[data-theme-picker]')!==null`)
			aux.MustElement("[data-theme-picker]").MustClick()
			awaitPage(aux, `() => document.querySelector('[data-theme-favorite="palette:catppuccin"]')?.getAttribute('aria-pressed')==='true'`)
			aux.MustElement("[data-theme-favorites-view]").MustClick()
			aux.MustElement(`[data-theme-favorite="palette:catppuccin"]`).MustClick()
			awaitPage(aux, `() => document.querySelectorAll('#theme-options [data-theme-id]').length===0 && document.activeElement.matches('dialog[open] input')`)
			aux.MustElement(".views button:first-child").MustClick()
			aux.MustEval(`() => { const color=document.querySelector('[data-theme-color]');color.value='green';color.dispatchEvent(new Event('change',{bubbles:true}));const mode=document.querySelector('[data-theme-appearance]');mode.value='light';mode.dispatchEvent(new Event('change',{bubbles:true})); }`)
			aux.MustElement("dialog[open] input").MustInput("green ")
			awaitPage(aux, `() => document.querySelectorAll('#theme-options [data-theme-id]').length>=5 && !document.querySelector('[data-theme-id="palette:colorhunt-green-pine"]') && !!document.querySelector('[data-theme-id="palette:colorhunt-green-meadow"]')`)
			aux.MustEval(`() => document.querySelector('.results-bar button').click()`)
			awaitPage(aux, fmt.Sprintf(`() => document.querySelectorAll('#theme-options [data-theme-id]').length===%d`, themeCount))
			if *uiArtifactDir != "" {
				data, err := aux.Screenshot(false, &proto.PageCaptureScreenshot{})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-theme-picker.png"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			aux.MustElement("dialog[open] input").MustInput("Postika Dark")
			awaitPage(aux, `() => document.querySelectorAll('#theme-options [data-theme-id]').length===1`)
			if err := aux.Keyboard.Type(input.Enter); err != nil {
				t.Fatal(err)
			}
			awaitPage(aux, `() => !document.documentElement.dataset.palette && document.documentElement.dataset.theme==='dark' && getComputedStyle(document.documentElement).backgroundColor==='rgb(21, 28, 25)'`)
			await(`() => !document.documentElement.dataset.palette && document.documentElement.dataset.theme==='dark'`)
			// Same run/entry IDs across accounts must never mix their data or actions.
			for _, id := range []string{"default", business.ID} {
				s, _ := m.session(id)
				s.postMu.Lock()
				s.postingRunID = 1
				s.posting = PostingStatus{State: "posting"}
				s.postingCancel = func() {}
				s.postingLogs = []PostingLog{{ID: 1, Level: "info", Timestamp: time.Now().UTC().Format(time.RFC3339Nano), Message: "Profile log: " + id, HasResponse: true}}
				s.postMu.Unlock()
			}
			awaitPage(aux, `() => document.querySelector('.log-title')?.textContent==='Profile log: default'`)
			aux.MustElement(".window-profile .account-trigger").MustClick()
			aux.MustElement(fmt.Sprintf(`[role=option][data-profile-id="%s"]`, business.ID)).MustClick()
			awaitPage(aux, fmt.Sprintf(`() => document.querySelector('.log-title')?.textContent==='Profile log: %s' && !document.body.innerText.includes('Profile log: default') && document.title.includes('Business')`, business.ID))
			if m.GetProfiles().Selected != business.ID {
				t.Fatal("switching the log viewer changed the main account")
			}
			aux.MustElement(".copy-response").MustClick()
			awaitPage(aux, `() => !document.querySelector('.copy-response').disabled`)
			if copiedLogProfile.Load() != business.ID {
				t.Fatal("copy response targeted another profile")
			}
			aux.MustElement(".controls button").MustClick()
			awaitPage(aux, `() => !document.querySelector('.controls button').disabled`)
			personal, _ := m.session("default")
			company, _ := m.session(business.ID)
			if personal.GetPostingStatus().PauseRequested || !company.GetPostingStatus().PauseRequested {
				t.Fatal("pause did not stay bound to the viewed profile")
			}
			// Simulate opening logs for the default profile in the retained viewer.
			aux.MustEval(`() => {const u=new URL(location.href);u.searchParams.set('profile','default');u.searchParams.set('account','Default profile');history.replaceState(null,'',u);window.dispatchEvent(new Event('postika:logs-profile'));}`)
			awaitPage(aux, `() => document.querySelector('.log-title')?.textContent==='Profile log: default' && document.querySelector('.window-profile .account-trigger').dataset.profileId==='default'`)
			for _, s := range []*GroupsService{personal, company} {
				s.postMu.Lock()
				s.postingCancel = nil
				s.posting.State = "complete"
				s.postingPaused = false
				s.postMu.Unlock()
			}
		}
		if err := aux.Close(); err != nil {
			t.Fatal(err)
		}
	}
	changeLanguage("id")
	changeLanguage("ar")
	page.MustActivate()
	page.MustElement("[data-features-card]").MustClick()
	eval(`() => document.querySelector('.view-switch button:first-child').click()`)
	await(fmt.Sprintf(`() => {const d=document.querySelector('#features-dialog');return d.open && document.querySelector('#features-heading').textContent==='الميزات وكيفية الاستخدام' && getComputedStyle(d).direction==='rtl' && d.innerText.includes('33 لغة · %d سمة')}`, themeCount))
	page.MustElement("[data-usage-guide]").MustClick()
	await(`() => document.querySelector('#features-heading').textContent==='الميزات وكيفية الاستخدام' && document.querySelector('.usage-guide').textContent.includes('كلاهما مطلوب') && getComputedStyle(document.querySelector('.usage-guide')).direction==='rtl'`)
	if *uiArtifactDir != "" {
		data, err := page.Screenshot(false, &proto.PageCaptureScreenshot{})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-usage-guide-arabic.png"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	page.MustElement("#features-dialog .close").MustClick()
	await(`() => !document.querySelector('#features-dialog').open`)
	await(`() => document.documentElement.dir==='rtl' && document.querySelector('#step-heading')?.textContent==='إنشاء منشور' && document.querySelector('#post-body')?.textContent==='Business draft'`)
	if err := page.Reload(); err != nil {
		t.Fatal(err)
	}
	await(`() => document.documentElement.lang==='ar' && document.documentElement.dir==='rtl' && document.documentElement.dataset.theme==='dark' && document.querySelector('#post-body')?.textContent==='Business draft'`)
	// Hebrew updates every retained window and dialog without changing drafts.
	changeLanguage("he")
	await(`() => document.documentElement.dir==='rtl' && document.querySelector('#step-heading')?.textContent==='יצירת פוסט' && document.querySelector('#post-body')?.textContent==='Business draft' && getComputedStyle(document.querySelector('#language-profile')).direction==='rtl'`)
	eval(`() => [...document.querySelectorAll('.app-menu button')].find(b=>b.textContent==='הוספת חשבון').click()`)
	page.MustElement("#account-name").MustInput("Business")
	page.MustElement(".add-account button[type=submit]").MustClick()
	await(`() => document.querySelector('.profile-error')?.textContent==='פרופיל חשבון בשם זה כבר קיים' && !document.querySelector('.profile-error details')`)
	page.MustElement(".add-account .action-button--secondary").MustClick()

	page.MustElement("[data-features-card]").MustClick()
	eval(`() => document.querySelector('.view-switch button:first-child').click()`)
	await(fmt.Sprintf(`() => {const d=document.querySelector('#features-dialog');return d.open && getComputedStyle(d).direction==='rtl' && document.querySelector('#features-heading').textContent==='תכונות ומדריך שימוש' && d.innerText.includes('33 שפות · %d ערכות נושא')}`, themeCount))
	page.MustElement("[data-usage-guide]").MustClick()
	await(`() => document.querySelector('.usage-guide').textContent.includes('שניהם נדרשים') && getComputedStyle(document.querySelector('.usage-guide')).direction==='rtl'`)
	page.MustElement("#features-dialog .close").MustClick()
	await(`() => !document.querySelector('#features-dialog').open && document.querySelector('[data-features-card]').getAttribute('aria-expanded')==='false'`)
	page.MustElement("[data-theme-picker]").MustClick()
	await(`() => {const d=document.querySelector('dialog:has(#theme-picker-heading)');return d.open && getComputedStyle(d).direction==='rtl' && document.querySelector('#theme-picker-heading').textContent==='ערכות צבעים'}`)
	eval(`() => document.querySelector('dialog:has(#theme-picker-heading)').close()`)
	selectAccount("default")
	await(`() => document.querySelector('.account-workspace:not([hidden]) #post-body')?.textContent==='Personal draft' && !document.querySelector('.account-workspace:not([hidden]) .next').disabled`)
	eval(`() => document.querySelector('.account-workspace:not([hidden]) .next').click()`)
	await(`() => document.querySelector('#step-heading')?.textContent==='בחירת קבוצות' && document.querySelector('#group-search')?.placeholder==='חיפוש קבוצות…'`)
	eval(`() => document.querySelector('.account-workspace:not([hidden]) .next').click()`)
	await(`() => document.querySelector('#step-heading')?.textContent==='פרסום או תזמון' && document.body.innerText.includes('מרווח בין פרסומים')`)
	eval(`() => [...document.querySelectorAll('.account-workspace:not([hidden]) .step-actions button')].find(b=>b.textContent==='תזמון').click()`)
	await(`() => document.querySelector('.date-time-picker') && document.querySelector('.month-navigation [aria-label="החודש הבא"]') && getComputedStyle(document.querySelector('.time-controls')).direction==='ltr'`)
	eval(`() => {const current=document.querySelector('.calendar .selected');window.hebrewSelectedDay=current.dataset.date;current.dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowLeft',bubbles:true}));}`)
	await(`() => {const next=new Date(window.hebrewSelectedDay+'T12:00:00');next.setDate(next.getDate()+1);const day=next.getFullYear()+'-'+String(next.getMonth()+1).padStart(2,'0')+'-'+String(next.getDate()).padStart(2,'0');return document.querySelector('.calendar .selected').dataset.date===day;}`)
	eval(`() => document.querySelector('.account-workspace:not([hidden]) .previous').click()`)
	eval(`() => document.querySelector('.account-workspace:not([hidden]) .previous').click()`)
	eval(`() => document.querySelector('.account-workspace:not([hidden]) .previous').click()`)
	selectAccount(business.ID)
	hebrewLogs, err := browser.Page(proto.TargetCreateTarget{URL: server.URL + "/?view=posting-logs&profile=" + business.ID + "&account=Business"})
	if err != nil {
		t.Fatal(err)
	}
	awaitPage(hebrewLogs, `() => document.documentElement.lang==='he' && document.documentElement.dir==='rtl' && document.querySelector('h1')?.textContent==='יומני פרסום' && document.querySelector('[aria-label="התקדמות הפרסום"]') && document.querySelector('progress[aria-label="קבוצות שטופלו"]') && document.querySelector('.window-account')===null && getComputedStyle(document.querySelector('.timeline')).direction==='rtl'`)
	page.MustActivate()
	if err := page.Reload(); err != nil {
		t.Fatal(err)
	}
	await(`() => document.documentElement.lang==='he' && document.documentElement.dir==='rtl' && document.querySelector('#step-heading')?.textContent==='יצירת פוסט' && document.querySelector('#post-body')?.textContent==='Business draft'`)
	changeLanguage("ja")
	await(`() => document.documentElement.dir==='ltr' && document.querySelector('#step-heading')?.textContent==='投稿を作成'`)
	awaitPage(hebrewLogs, `() => document.documentElement.lang==='ja' && document.documentElement.dir==='ltr' && document.querySelector('h1')?.textContent==='投稿ログ'`)
	if err := hebrewLogs.Close(); err != nil {
		t.Fatal(err)
	}
	// Exercise every bundled catalog; locale loading must work without external services.
	for _, code := range []string{"id", "cs", "da", "de", "en", "es", "fr", "hr", "it", "sw", "hu", "nl", "pl", "pt-BR", "ro", "sk", "sv", "vi", "tr", "el", "bg", "ru", "uk", "ar", "he", "mr", "hi", "bn", "te", "th", "ko", "zh-CN", "ja"} {
		changeLanguage(code)
		await(`() => document.querySelector('#post-body')?.textContent==='Business draft' && document.querySelector('#step-heading')?.textContent.length>0`)
		if code != "en" {
			await(`() => document.querySelector('[data-theme-picker]')?.getAttribute('aria-label') !== 'Color themes'`)
			eval(`() => document.querySelector('#account-profile').click()`)
			await(`() => document.querySelector('#account-options [data-profile-id="default"] .account-name')?.textContent !== 'Default profile' && document.querySelector('#account-options [data-profile-id="default"] .account-name')?.textContent.length > 0 && document.querySelector('#account-profile .account-name')?.textContent==='Business'`)
			eval(`() => document.querySelector('#account-profile').click()`)
			await(`() => !document.querySelector('.account-workspace:not([hidden])').innerText.includes('Write your post and add images') && !document.querySelector('.account-workspace:not([hidden])').innerText.includes('Load groups and choose where to post') && !document.querySelector('.account-workspace:not([hidden])').innerText.includes('Review, set preferences, then post now or schedule') && !document.querySelector('.editor-footer')?.textContent.includes('characters') && !document.querySelector('#image-formats')?.textContent.includes('Select multiple images')`)
		}
	}
	// Unsupported saved preferences recover to source English on restart.
	eval(`() => {localStorage.setItem('postika:language','unsupported-locale');localStorage.setItem('postika:theme','unsupported-theme')}`)
	if err := page.Reload(); err != nil {
		t.Fatal(err)
	}
	await(`() => document.documentElement.lang==='en' && document.documentElement.dataset.theme==='light' && document.querySelector('#step-heading')?.textContent==='Create post'`)
	// First launch follows the webview's ordered language preferences without
	// saving an automatic choice. An explicit choice must survive a restart.
	removePreferredLanguages, err := page.EvalOnNewDocument(`Object.defineProperty(navigator,'languages',{configurable:true,get:()=>['fi-FI','sw-KE','en-US']});Object.defineProperty(navigator,'language',{configurable:true,get:()=> 'fi-FI'});`)
	if err != nil {
		t.Fatal(err)
	}
	eval(`() => localStorage.removeItem('postika:language')`)
	if err := page.Reload(); err != nil {
		t.Fatal(err)
	}
	await(`() => document.documentElement.lang==='sw' && document.documentElement.dir==='ltr' && document.querySelector('#post-body')?.textContent==='Business draft' && document.querySelector('[data-features-card]')?.textContent.includes('Jinsi ya kutumia') && localStorage.getItem('postika:language')===null`)
	changeLanguage("en")
	if err := page.Reload(); err != nil {
		t.Fatal(err)
	}
	await(`() => document.documentElement.lang==='en' && document.querySelector('#step-heading')?.textContent==='Create post' && localStorage.getItem('postika:language')==='en'`)
	eval(`() => localStorage.setItem('postika:language','unsupported-locale')`)
	if err := page.Reload(); err != nil {
		t.Fatal(err)
	}
	await(`() => document.documentElement.lang==='sw' && document.querySelector('#post-body')?.textContent==='Business draft'`)
	changeLanguage("en")
	if err := removePreferredLanguages(); err != nil {
		t.Fatal(err)
	}
	// The add-account flow creates a fresh workspace and requests its own login.
	eval(`() => [...document.querySelectorAll('.app-menu button')].find(b=>b.textContent==='Add account').click()`)
	await(`() => document.querySelector('#add-account-dialog')?.open && document.activeElement.id==='account-name' && getComputedStyle(document.querySelector('#add-account-dialog')).backgroundColor===getComputedStyle(document.querySelector('.top-bar')).backgroundColor && document.querySelector('#add-account-dialog .action-button--primary').disabled`)
	if err := page.Keyboard.Type(input.Escape); err != nil {
		t.Fatal(err)
	}
	await(`() => !document.querySelector('#add-account-dialog')?.open && document.activeElement.textContent==='Add account'`)
	eval(`() => [...document.querySelectorAll('.app-menu button')].find(b=>b.textContent==='Add account').click()`)
	page.MustElement("#account-name").MustInput("https://web.facebook.com/swiftlineMotors")
	page.MustElement(".add-account button[type=submit]").MustClick()
	await(`() => document.querySelector('#add-account-dialog')?.open && document.querySelector('#account-name').validationMessage==='Account names cannot be URLs'`)
	page.MustElement("#account-name").MustSelectAllText().MustInput("Third account")
	page.MustElement("#new-account-login-username").MustInput("third@example.com")
	page.MustElement("#new-account-login-password").MustInput("third-fixture-password")
	eval(`async () => {document.querySelector('#add-account-form').requestSubmit();await new Promise(resolve=>setTimeout(resolve,300));}`)
	if list := m.GetProfiles(); len(list.Profiles) != 2 {
		t.Fatal("account creation accepted a submission without its Create button")
	}

	if *uiArtifactDir != "" {
		data, err := page.Screenshot(false, &proto.PageCaptureScreenshot{})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-add-account.png"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	page.MustElement("#account-name").MustFocus()
	if err := page.Keyboard.Type(input.Enter); err != nil {
		t.Fatal(err)
	}
	await(`() => !document.querySelector('#add-account-dialog')?.open && document.querySelector('#account-profile .account-name')?.textContent==='Third account' && document.querySelector('#step-heading')?.textContent==='Select groups' && !document.querySelector('.groups-list')`)
	changeLanguage("id")
	eval(`() => document.querySelector('.account-workspace:not([hidden]) .previous').click()`)
	await(`() => document.querySelector('.placeholder')?.textContent==='Apa yang ingin Anda bagikan?' && document.querySelector('.editor-footer')?.textContent.includes('0 karakter') && document.querySelector('#browse-instruction')?.textContent.includes('telusuri gambar')`)
	changeLanguage("en")
	// Rename from the hovered row without switching accounts or replacing its
	// draft, and keep the same operation available in the shared logs window.
	thirdID := m.GetProfiles().Selected
	if login, err := m.GetProfileLogin(thirdID); err != nil || login.Username != "third@example.com" || !login.PasswordSaved {
		t.Fatal("create dialog did not save optional login", err)
	}
	page.MustElement("#post-body").MustInput("Draft kept through rename")
	page.MustElement("#account-profile").MustClick()
	page.MustElement(fmt.Sprintf(`#account-options [data-profile-id="%s"]`, business.ID)).MustHover()
	await(fmt.Sprintf(`() => getComputedStyle(document.querySelector('[data-rename-profile="%s"]')).opacity==='1'`, business.ID))
	page.MustElement(fmt.Sprintf(`[data-rename-profile="%s"]`, business.ID)).MustClick()
	await(`() => document.querySelector('#rename-profile-dialog')?.open && document.activeElement.id==='rename-profile-name' && document.querySelector('#rename-profile-name').value==='Business' && document.querySelector('#account-profile .account-name').textContent==='Third account'`)
	page.MustElement("#rename-profile-name").MustSelectAllText().MustInput("Business renamed")
	await(`() => !document.querySelector('#edit-account-login-username').disabled`)
	page.MustElement("#edit-account-login-username").MustInput("business@example.com")
	page.MustElement("#edit-account-login-password").MustInput("business-fixture-password")
	if *uiArtifactDir != "" {
		data, err := page.Screenshot(false, &proto.PageCaptureScreenshot{})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-rename-profile.png"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := page.Keyboard.Type(input.Enter); err != nil {
		t.Fatal(err)
	}
	await(`() => !document.querySelector('#rename-profile-dialog') && document.activeElement.id==='account-profile' && document.querySelector('#account-profile .account-name').textContent==='Third account' && document.querySelector('#post-body').textContent==='Draft kept through rename'`)
	if list := m.GetProfiles(); list.Selected != thirdID || len(list.Profiles) != 3 || list.Profiles[1].ID != business.ID || list.Profiles[1].Name != "Business renamed" {
		t.Fatalf("rename changed identity or selection: %+v", list)
	}
	page.MustElement("#account-profile").MustClick()
	page.MustElement("#account-search").MustInput("Business renamed")
	await(`() => document.querySelectorAll('#account-options [role=option]').length===1`)
	if err := page.Keyboard.Type(input.F2); err != nil {
		t.Fatal(err)
	}
	await(`() => document.querySelector('#rename-profile-name')?.value==='Business renamed'`)
	await(`() => document.querySelector('#edit-account-login-username')?.value==='business@example.com' && document.querySelector('#edit-account-login-password')?.value===''`)
	page.MustElement("#rename-profile-name").MustSelectAllText().MustInput("Third account")
	page.MustElement(`#rename-profile-dialog button[type=submit]`).MustClick()
	await(`() => document.querySelector('#rename-profile-dialog [role=alert]')?.textContent==='An account profile with this name already exists'`)
	if err := page.Keyboard.Type(input.Escape); err != nil {
		t.Fatal(err)
	}
	await(`() => !document.querySelector('#rename-profile-dialog') && document.activeElement.id==='account-profile'`)
	if m.GetProfiles().Profiles[1].Name != "Business renamed" {
		t.Fatal("cancelled duplicate rename changed profile")
	}
	renameLogs, err := browser.Page(proto.TargetCreateTarget{URL: server.URL + "/?view=posting-logs&profile=" + business.ID + "&account=Business%20renamed"})
	if err != nil {
		t.Fatal(err)
	}
	awaitPage(renameLogs, `() => document.querySelector('#account-profile .account-name')?.textContent==='Business renamed'`)
	renameLogs.MustElement("#account-profile").MustClick()
	renameLogs.MustElement(fmt.Sprintf(`#account-options [data-profile-id="%s"]`, business.ID)).MustHover()
	renameLogs.MustElement(fmt.Sprintf(`[data-rename-profile="%s"]`, business.ID)).MustClick()
	awaitPage(renameLogs, `() => document.querySelector('#rename-profile-name')?.value==='Business renamed'`)
	awaitPage(renameLogs, `() => document.querySelector('#edit-account-login-username')?.value==='business@example.com' && !!document.querySelector('#rename-profile-dialog input[type=checkbox]')`)
	renameLogs.MustElement(`#rename-profile-dialog input[type=checkbox]`).MustClick()
	renameLogs.MustElement("#rename-profile-name").MustSelectAllText().MustInput("Business logs")
	renameLogs.MustElement(`#rename-profile-dialog button[type=submit]`).MustClick()
	awaitPage(renameLogs, `() => !document.querySelector('#rename-profile-dialog') && document.querySelector('#account-profile .account-name').textContent==='Business logs' && document.title.includes('Business logs') && new URLSearchParams(location.search).get('account')==='Business logs'`)
	if login, err := m.GetProfileLogin(business.ID); err != nil || login.PasswordSaved || login.Username != "" {
		t.Fatal("edit dialog did not remove saved login", err)
	}
	if err := renameLogs.Close(); err != nil {
		t.Fatal(err)
	}
	page.MustElement("#account-profile").MustClick()
	await(fmt.Sprintf(`() => document.querySelector('#account-options [data-profile-id="%s"] .account-name')?.textContent==='Business logs'`, business.ID))
	if err := page.Keyboard.Type(input.Escape); err != nil {
		t.Fatal(err)
	}
	if list := m.GetProfiles(); list.Selected != thirdID || len(list.Profiles) != 3 {
		t.Fatal("log-window rename changed selected profile")
	}
	closed.Store(false)
	eval(`() => document.querySelector('[aria-label="Close window"]').click()`)
	await(`() => !document.querySelector('[aria-label="Close window"]').disabled`)
	if !closed.Load() {
		t.Fatal("close did not reach native window API")
	}
	if len(m.GetProfiles().Profiles) != 3 {
		t.Fatal("add account did not persist profile")
	}
	// The switcher adds accounts through the same modal, leaving the top-bar
	// entry available. Escape and cancelled deletion must leave every draft intact.
	page.MustElement("#account-profile").MustClick()
	page.MustElement("[data-add-account]").MustClick()
	await(`() => document.querySelector('#add-account-dialog')?.open && document.activeElement.id==='account-name'`)
	if err := page.Keyboard.Type(input.Escape); err != nil {
		t.Fatal(err)
	}
	await(`() => !document.querySelector('#add-account-dialog') && document.activeElement.id==='account-profile'`)
	page.MustElement("#account-profile").MustClick()
	page.MustElement(fmt.Sprintf(`#account-options [data-profile-id="%s"]`, business.ID)).MustHover()
	page.MustElement(fmt.Sprintf(`[data-delete-profile="%s"]`, business.ID)).MustClick()
	await(`() => document.querySelector('#delete-profile-dialog')?.open && document.querySelector('#delete-profile-dialog .profile-name').textContent==='Business logs' && document.activeElement.textContent==='Cancel'`)
	if *uiArtifactDir != "" {
		data, err := page.Screenshot(false, &proto.PageCaptureScreenshot{})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(*uiArtifactDir, "postika-delete-profile.png"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := page.Keyboard.Type(input.Escape); err != nil {
		t.Fatal(err)
	}
	await(`() => !document.querySelector('#delete-profile-dialog') && document.querySelector('#post-body').textContent==='Draft kept through rename'`)
	if len(m.GetProfiles().Profiles) != 3 {
		t.Fatal("cancel deleted a profile")
	}
	// Delete from another window while the main workspace still has the profile
	// mounted. Its pending autosaves must not restore the removed draft/images.
	deleteLogs, err := browser.Page(proto.TargetCreateTarget{URL: server.URL + "/?view=posting-logs&profile=" + business.ID})
	if err != nil {
		t.Fatal(err)
	}
	awaitPage(deleteLogs, `() => document.querySelector('#account-profile .account-name')?.textContent==='Business logs'`)
	deleteLogs.MustElement("#account-profile").MustClick()
	deleteLogs.MustElement(fmt.Sprintf(`#account-options [data-profile-id="%s"]`, business.ID)).MustHover()
	deleteLogs.MustElement(fmt.Sprintf(`[data-delete-profile="%s"]`, business.ID)).MustClick()
	deleteLogs.MustElement("#delete-profile-dialog .delete-confirm").MustClick()
	awaitPage(deleteLogs, `() => !document.querySelector('#delete-profile-dialog') && document.querySelector('#account-profile .account-name')?.textContent==='Third account'`)
	await(fmt.Sprintf(`() => !document.querySelector('.account-workspace [data-profile-id="%s"]') && document.querySelector('#post-body').textContent==='Draft kept through rename'`, business.ID))
	await(fmt.Sprintf(`async () => {const db=await new Promise(r=>{const q=indexedDB.open('postika-account-drafts',2);q.onsuccess=()=>r(q.result)});const draft=await new Promise(r=>{const q=db.transaction('drafts').objectStore('drafts').get('%s');q.onsuccess=()=>r(q.result)});const keys=await new Promise(r=>{const q=db.transaction('images').objectStore('images').getAllKeys();q.onsuccess=()=>r(q.result)});db.close();return !draft && !keys.some(key=>key.startsWith('%s:'));}`, business.ID, business.ID))
	if len(m.GetProfiles().Profiles) != 2 || m.GetProfiles().Selected != thirdID {
		t.Fatal("deleting background profile changed main selection")
	}
	// Deleting the selected account selects the surviving account; deleting the
	// last account leaves an empty switcher with a working Add account action.
	if _, err := page.Activate(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{thirdID, "default"} {
		await(`() => !document.querySelector('#account-profile').disabled && !document.querySelector('dialog[open]')`)
		page.MustElement("#account-profile").MustClick()
		page.MustElement(fmt.Sprintf(`#account-options [data-profile-id="%s"]`, id)).MustHover()
		page.MustElement(fmt.Sprintf(`[data-delete-profile="%s"]`, id)).MustClick()
		page.MustElement("#delete-profile-dialog .delete-confirm").MustClick()
		await(`() => !document.querySelector('#delete-profile-dialog')`)
	}
	await(`() => !document.querySelector('.account-workspace') && document.querySelector('.loading')?.textContent==='Add an account to get started.'`)
	awaitPage(deleteLogs, `() => !document.querySelector('.logs-window') && document.body.textContent.includes('Add an account to get started.')`)
	if err := page.Reload(); err != nil {
		t.Fatal(err)
	}
	await(`() => document.querySelector('.loading')?.textContent==='Add an account to get started.' && !document.querySelector('#account-profile').disabled`)
	page.MustElement("#account-profile").MustClick()
	page.MustElement("[data-add-account]").MustClick()
	page.MustElement("#account-name").MustInput("Fresh account")
	page.MustElement("#add-account-dialog button[type=submit]").MustClick()
	await(`() => !document.querySelector('#add-account-dialog') && document.querySelector('#account-profile .account-name')?.textContent==='Fresh account' && [...document.querySelectorAll('.app-menu button')].some(button=>button.textContent==='Add account')`)
	if list := m.GetProfiles(); len(list.Profiles) != 1 || list.Selected == "default" {
		t.Fatal("fresh profile reused deleted login", list)
	}
	if err := deleteLogs.Close(); err != nil {
		t.Fatal(err)
	}

}
