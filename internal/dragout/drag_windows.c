#define COBJMACROS
#define INITGUID
#include "drag_windows.h"
#include <ole2.h>
#include <shlobj.h>
#include <shldisp.h>
#include <shobjidl.h>
#include <stddef.h>

extern HRESULT goFiles(uintptr_t h, HGLOBAL *out);
extern HRESULT goSize(uintptr_t h, LONG i, int64_t *size);
extern HRESULT goRead(uintptr_t h, LONG i, void *buf, ULONG n, int64_t off, ULONG *got);
extern void goEnd(uintptr_t h, int ok);
extern void goClose(uintptr_t h);

static const IID iid_async = {0x3D8B0590, 0xF691, 0x11d2, {0x8E, 0xA9, 0x00, 0x60, 0x97, 0xDF, 0x5B, 0xD4}};

static UINT fmt_files, fmt_contents, fmt_effect;

// --- the object that offers the files ---

typedef struct {
	IDataObjectVtbl *data;
	IDataObjectAsyncCapabilityVtbl *async;
	LONG refs;
	LONG busy; // another program is copying in the background
	uintptr_t h;
} Object;

static Object *of_async(IDataObjectAsyncCapability *p) { return (Object *)((char *)p - offsetof(Object, async)); }

static HRESULT STDMETHODCALLTYPE obj_query(IDataObject *p, REFIID id, void **out) {
	Object *o = (Object *)p;
	if (IsEqualIID(id, &IID_IUnknown) || IsEqualIID(id, &IID_IDataObject)) *out = &o->data;
	else if (IsEqualIID(id, &iid_async)) *out = &o->async;
	else { *out = NULL; return E_NOINTERFACE; }
	InterlockedIncrement(&o->refs);
	return S_OK;
}
static ULONG STDMETHODCALLTYPE obj_addref(IDataObject *p) { return InterlockedIncrement(&((Object *)p)->refs); }
static ULONG STDMETHODCALLTYPE obj_release(IDataObject *p) {
	Object *o = (Object *)p;
	LONG n = InterlockedDecrement(&o->refs);
	if (n == 0) {
		goClose(o->h); // also covers a program that went away halfway
		free(o);
	}
	return n;
}

// --- the contents of one file ---

typedef struct {
	IStreamVtbl *v;
	LONG refs;
	SRWLOCK lock;
	int64_t pos, size;
	LONG i;
	Object *o;
} Stream;

static HRESULT STDMETHODCALLTYPE st_query(IStream *p, REFIID id, void **out) {
	if (IsEqualIID(id, &IID_IUnknown) || IsEqualIID(id, &IID_ISequentialStream) || IsEqualIID(id, &IID_IStream)) {
		*out = p;
		InterlockedIncrement(&((Stream *)p)->refs);
		return S_OK;
	}
	*out = NULL;
	return E_NOINTERFACE;
}
static ULONG STDMETHODCALLTYPE st_addref(IStream *p) { return InterlockedIncrement(&((Stream *)p)->refs); }
static ULONG STDMETHODCALLTYPE st_release(IStream *p) {
	Stream *s = (Stream *)p;
	LONG n = InterlockedDecrement(&s->refs);
	if (n == 0) {
		obj_release((IDataObject *)s->o);
		free(s);
	}
	return n;
}
static HRESULT STDMETHODCALLTYPE st_read(IStream *p, void *buf, ULONG n, ULONG *got) {
	Stream *s = (Stream *)p;
	ULONG c = 0;
	AcquireSRWLockExclusive(&s->lock);
	HRESULT hr = goRead(s->o->h, s->i, buf, n, s->pos, &c);
	s->pos += c;
	ReleaseSRWLockExclusive(&s->lock);
	if (got) *got = c;
	return FAILED(hr) ? hr : c < n ? S_FALSE : S_OK;
}
static HRESULT STDMETHODCALLTYPE st_write(IStream *p, const void *b, ULONG n, ULONG *did) { return STG_E_ACCESSDENIED; }
static HRESULT STDMETHODCALLTYPE st_seek(IStream *p, LARGE_INTEGER to, DWORD from, ULARGE_INTEGER *now) {
	Stream *s = (Stream *)p;
	HRESULT hr = S_OK;
	AcquireSRWLockExclusive(&s->lock);
	int64_t at = to.QuadPart;
	if (from == STREAM_SEEK_CUR) at += s->pos;
	else if (from == STREAM_SEEK_END) at += s->size;
	else if (from != STREAM_SEEK_SET) hr = STG_E_INVALIDFUNCTION;
	if (SUCCEEDED(hr) && at < 0) hr = STG_E_INVALIDFUNCTION;
	if (SUCCEEDED(hr)) s->pos = at;
	if (now) now->QuadPart = s->pos;
	ReleaseSRWLockExclusive(&s->lock);
	return hr;
}
static HRESULT STDMETHODCALLTYPE st_setsize(IStream *p, ULARGE_INTEGER n) { return STG_E_ACCESSDENIED; }
static HRESULT STDMETHODCALLTYPE st_copyto(IStream *p, IStream *to, ULARGE_INTEGER n, ULARGE_INTEGER *rd, ULARGE_INTEGER *wr) {
	const ULONG step = 256 << 10;
	ULONGLONG left = n.QuadPart, done = 0;
	HRESULT hr = S_OK;
	char *buf = malloc(step);
	if (!buf) return E_OUTOFMEMORY;
	while (left > 0) {
		ULONG want = left < step ? (ULONG)left : step, got = 0;
		hr = st_read(p, buf, want, &got);
		if (FAILED(hr) || got == 0) break;
		for (ULONG at = 0, did = 0; at < got; at += did) {
			did = 0;
			hr = IStream_Write(to, buf + at, got - at, &did);
			if (SUCCEEDED(hr) && did == 0) hr = STG_E_MEDIUMFULL;
			if (FAILED(hr)) goto out;
		}
		done += got;
		left -= got;
	}
out:
	free(buf);
	if (rd) rd->QuadPart = done;
	if (wr) wr->QuadPart = done;
	return FAILED(hr) ? hr : S_OK;
}
static HRESULT STDMETHODCALLTYPE st_commit(IStream *p, DWORD f) { return S_OK; }
static HRESULT STDMETHODCALLTYPE st_revert(IStream *p) { return S_OK; }
static HRESULT STDMETHODCALLTYPE st_lock(IStream *p, ULARGE_INTEGER a, ULARGE_INTEGER b, DWORD t) { return STG_E_INVALIDFUNCTION; }
static HRESULT STDMETHODCALLTYPE st_stat(IStream *p, STATSTG *st, DWORD f) {
	if (!st) return STG_E_INVALIDPOINTER;
	ZeroMemory(st, sizeof *st);
	st->type = STGTY_STREAM;
	st->cbSize.QuadPart = ((Stream *)p)->size;
	st->grfMode = STGM_READ;
	return S_OK;
}
static HRESULT new_stream(Object *o, LONG i, int64_t pos, IStream **out);
static HRESULT STDMETHODCALLTYPE st_clone(IStream *p, IStream **out) {
	Stream *s = (Stream *)p;
	return new_stream(s->o, s->i, s->pos, out);
}
static IStreamVtbl stream_vtbl = {st_query, st_addref, st_release, st_read, st_write, st_seek, st_setsize, st_copyto, st_commit, st_revert, st_lock, st_lock, st_stat, st_clone};

static HRESULT new_stream(Object *o, LONG i, int64_t pos, IStream **out) {
	int64_t size;
	*out = NULL;
	HRESULT hr = goSize(o->h, i, &size);
	if (FAILED(hr)) return hr;
	Stream *s = calloc(1, sizeof *s);
	if (!s) return E_OUTOFMEMORY;
	s->v = &stream_vtbl;
	s->refs = 1;
	InitializeSRWLock(&s->lock);
	s->pos = pos;
	s->size = size;
	s->i = i;
	s->o = o;
	InterlockedIncrement(&o->refs);
	*out = (IStream *)s;
	return S_OK;
}

// --- IDataObject ---

static HRESULT STDMETHODCALLTYPE obj_has(IDataObject *p, FORMATETC *f) {
	if (!f) return E_POINTER;
	if (f->dwAspect != DVASPECT_CONTENT) return DV_E_DVASPECT;
	if (f->cfFormat == fmt_contents) return f->tymed & TYMED_ISTREAM ? S_OK : DV_E_TYMED;
	if (f->cfFormat == fmt_files || f->cfFormat == fmt_effect) return f->tymed & TYMED_HGLOBAL ? S_OK : DV_E_TYMED;
	return DV_E_FORMATETC;
}
static HRESULT STDMETHODCALLTYPE obj_get(IDataObject *p, FORMATETC *f, STGMEDIUM *m) {
	Object *o = (Object *)p;
	if (!m) return E_POINTER;
	ZeroMemory(m, sizeof *m);
	HRESULT hr = obj_has(p, f);
	if (FAILED(hr)) return hr;
	if (f->cfFormat == fmt_contents) {
		// lindex says which file. One program asks for -1 if there is only one.
		hr = new_stream(o, f->lindex < 0 ? 0 : f->lindex, 0, &m->pstm);
		if (SUCCEEDED(hr)) m->tymed = TYMED_ISTREAM;
		return hr;
	}
	if (f->cfFormat == fmt_files) hr = goFiles(o->h, &m->hGlobal);
	else {
		m->hGlobal = GlobalAlloc(GHND, sizeof(DWORD));
		if (!m->hGlobal) return E_OUTOFMEMORY;
		*(DWORD *)GlobalLock(m->hGlobal) = DROPEFFECT_COPY;
		GlobalUnlock(m->hGlobal);
	}
	if (SUCCEEDED(hr)) m->tymed = TYMED_HGLOBAL;
	return hr;
}
static HRESULT STDMETHODCALLTYPE obj_gethere(IDataObject *p, FORMATETC *f, STGMEDIUM *m) { return E_NOTIMPL; }
static HRESULT STDMETHODCALLTYPE obj_canon(IDataObject *p, FORMATETC *in, FORMATETC *out) {
	if (out) out->ptd = NULL;
	return E_NOTIMPL;
}
static HRESULT STDMETHODCALLTYPE obj_set(IDataObject *p, FORMATETC *f, STGMEDIUM *m, BOOL rel) { return E_NOTIMPL; }
static HRESULT STDMETHODCALLTYPE obj_enum(IDataObject *p, DWORD dir, IEnumFORMATETC **out) {
	*out = NULL;
	if (dir != DATADIR_GET) return E_NOTIMPL;
	FORMATETC f[] = {
		{fmt_files, NULL, DVASPECT_CONTENT, -1, TYMED_HGLOBAL},
		{fmt_contents, NULL, DVASPECT_CONTENT, -1, TYMED_ISTREAM},
		{fmt_effect, NULL, DVASPECT_CONTENT, -1, TYMED_HGLOBAL},
	};
	return SHCreateStdEnumFmtEtc(3, f, out);
}
static HRESULT STDMETHODCALLTYPE obj_advise(IDataObject *p, FORMATETC *f, DWORD a, IAdviseSink *s, DWORD *c) { return OLE_E_ADVISENOTSUPPORTED; }
static HRESULT STDMETHODCALLTYPE obj_unadvise(IDataObject *p, DWORD c) { return OLE_E_ADVISENOTSUPPORTED; }
static HRESULT STDMETHODCALLTYPE obj_enumadvise(IDataObject *p, IEnumSTATDATA **e) { return OLE_E_ADVISENOTSUPPORTED; }
static IDataObjectVtbl data_vtbl = {obj_query, obj_addref, obj_release, obj_get, obj_gethere, obj_has, obj_canon, obj_set, obj_enum, obj_advise, obj_unadvise, obj_enumadvise};

// --- copying in the background, so that neither program freezes ---

static HRESULT STDMETHODCALLTYPE as_query(IDataObjectAsyncCapability *p, REFIID id, void **out) { return obj_query((IDataObject *)of_async(p), id, out); }
static ULONG STDMETHODCALLTYPE as_addref(IDataObjectAsyncCapability *p) { return obj_addref((IDataObject *)of_async(p)); }
static ULONG STDMETHODCALLTYPE as_release(IDataObjectAsyncCapability *p) { return obj_release((IDataObject *)of_async(p)); }
static HRESULT STDMETHODCALLTYPE as_setmode(IDataObjectAsyncCapability *p, BOOL on) { return S_OK; }
static HRESULT STDMETHODCALLTYPE as_getmode(IDataObjectAsyncCapability *p, BOOL *on) { *on = TRUE; return S_OK; }
static HRESULT STDMETHODCALLTYPE as_start(IDataObjectAsyncCapability *p, IBindCtx *c) { InterlockedExchange(&of_async(p)->busy, 1); return S_OK; }
static HRESULT STDMETHODCALLTYPE as_busy(IDataObjectAsyncCapability *p, BOOL *on) { *on = of_async(p)->busy != 0; return S_OK; }
static HRESULT STDMETHODCALLTYPE as_end(IDataObjectAsyncCapability *p, HRESULT hr, IBindCtx *c, DWORD effect) {
	InterlockedExchange(&of_async(p)->busy, 0);
	goEnd(of_async(p)->h, SUCCEEDED(hr) && effect != DROPEFFECT_NONE);
	return S_OK;
}
static IDataObjectAsyncCapabilityVtbl async_vtbl = {as_query, as_addref, as_release, as_setmode, as_getmode, as_start, as_busy, as_end};

static HRESULT make_object(uintptr_t h, IStream **ticket) {
	fmt_files = RegisterClipboardFormatW(L"FileGroupDescriptorW");
	fmt_contents = RegisterClipboardFormatW(L"FileContents");
	fmt_effect = RegisterClipboardFormatW(L"Preferred DropEffect");
	Object *o = calloc(1, sizeof *o);
	if (!o) { goClose(h); return E_OUTOFMEMORY; }
	o->data = &data_vtbl;
	o->async = &async_vtbl;
	o->refs = 1;
	o->h = h;
	HRESULT hr = CoMarshalInterThreadInterfaceInStream(&IID_IDataObject, (IUnknown *)o, ticket);
	obj_release((IDataObject *)o);
	return hr;
}
HRESULT take_object(IStream *ticket, IDataObject **out) { return CoGetInterfaceAndReleaseStream(ticket, &IID_IDataObject, (void **)out); }
void release_object(IDataObject *obj) { IDataObject_Release(obj); }

struct order { uintptr_t h; IStream *ticket; HRESULT hr; };
static DWORD WINAPI object_thread(void *p) {
	struct order *o = p;
	o->hr = CoInitializeEx(NULL, COINIT_MULTITHREADED);
	if (FAILED(o->hr)) { goClose(o->h); return 0; }
	o->hr = make_object(o->h, &o->ticket);
	CoUninitialize();
	return 0;
}
// Go may hand out a thread that is already in another apartment, so this makes
// its own.
HRESULT new_object(uintptr_t h, IStream **ticket) {
	static CO_MTA_USAGE_COOKIE keep; // the apartment must outlast the thread
	struct order o = {h, NULL, E_FAIL};
	HANDLE t = NULL;
	HRESULT hr = keep ? S_OK : CoIncrementMTAUsage(&keep);
	if (SUCCEEDED(hr) && !(t = CreateThread(NULL, 0, object_thread, &o, 0, NULL))) hr = E_FAIL;
	if (FAILED(hr)) { goClose(h); return hr; }
	WaitForSingleObject(t, INFINITE);
	CloseHandle(t);
	*ticket = o.ticket;
	return o.hr;
}

HRESULT enter_window_thread(void) { return OleInitialize(NULL); }

// --- the drag itself ---

static HRESULT STDMETHODCALLTYPE src_query(IDropSource *p, REFIID id, void **out) {
	if (IsEqualIID(id, &IID_IUnknown) || IsEqualIID(id, &IID_IDropSource)) { *out = p; return S_OK; }
	*out = NULL;
	return E_NOINTERFACE;
}
static ULONG STDMETHODCALLTYPE src_ref(IDropSource *p) { return 1; }
static HRESULT STDMETHODCALLTYPE src_continue(IDropSource *p, BOOL esc, DWORD keys) {
	if (esc || (keys & MK_RBUTTON)) return DRAGDROP_S_CANCEL;
	return keys & MK_LBUTTON ? S_OK : DRAGDROP_S_DROP;
}
static HRESULT STDMETHODCALLTYPE src_feedback(IDropSource *p, DWORD effect) { return DRAGDROP_S_USEDEFAULTCURSORS; }
static IDropSourceVtbl src_vtbl = {src_query, src_ref, src_ref, src_continue, src_feedback};
static IDropSource src = {&src_vtbl};

// is_busy reports whether the other program went on copying in the background.
int is_busy(IDataObject *obj) {
	IDataObjectAsyncCapability *a;
	BOOL busy = FALSE;
	if (SUCCEEDED(IDataObject_QueryInterface(obj, &iid_async, (void **)&a))) {
		a->lpVtbl->InOperation(a, &busy);
		a->lpVtbl->Release(a);
	}
	return busy;
}

HRESULT run_drag(uintptr_t window, IDataObject *obj, int *dropped) {
	DWORD effect = DROPEFFECT_NONE;
	HWND wnd = (HWND)window;
	*dropped = 0;
	if (!(GetKeyState(VK_LBUTTON) & 0x8000)) return DRAGDROP_S_CANCEL; // let go already
	HRESULT hr = DoDragDrop(obj, &src, DROPEFFECT_COPY, &effect);
	if (hr == DRAGDROP_S_DROP) *dropped = is_busy(obj) ? 2 : effect != DROPEFFECT_NONE;
	// The window saw the button go down but not up. Tell it, or if the button is
	// still down because Esc was pressed, let it see that for itself.
	if (GetKeyState(VK_LBUTTON) & 0x8000) SetCapture(wnd);
	else PostMessageW(wnd, WM_LBUTTONUP, 0, 0);
	return hr;
}
