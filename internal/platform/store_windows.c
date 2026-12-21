// The few Windows Runtime calls an app from the Microsoft Store needs. The
// toolchain's headers don't have these interfaces, so they are declared here,
// in the order Windows' own metadata lists them.
#define COBJMACROS
#include <windows.h>
#include <roapi.h>
#include <winstring.h>
#include <inspectable.h>
#include "store_windows.h"

static const GUID IID_StartupStatics = {0xee5b60bd, 0xa148, 0x41a7, {0xb2, 0x6e, 0xe8, 0xb8, 0x8a, 0x1e, 0x62, 0xf8}};
static const GUID IID_InstanceStatics = {0x9d11e77f, 0x9ea6, 0x47af, {0xa6, 0xec, 0x46, 0x78, 0x4c, 0x5b, 0xa2, 0x54}};
static const GUID IID_Info = {0x00000036, 0, 0, {0xc0, 0, 0, 0, 0, 0, 0, 0x46}};

#define BASE(T) \
	HRESULT(WINAPI *QueryInterface)(T *, REFIID, void **); \
	ULONG(WINAPI *AddRef)(T *); \
	ULONG(WINAPI *Release)(T *); \
	void *GetIids, *GetRuntimeClassName, *GetTrustLevel;

typedef struct Async Async; // IAsyncOperation<T>; every T used here fits a pointer
struct Async { const struct { BASE(Async) void *put_Completed, *get_Completed; HRESULT(WINAPI *GetResults)(Async *, void *); } *v; };

typedef struct Info Info; // IAsyncInfo
struct Info { const struct { BASE(Info) void *get_Id; HRESULT(WINAPI *get_Status)(Info *, int *); } *v; };

typedef struct Task Task; // IStartupTask
struct Task { const struct { BASE(Task)
	HRESULT(WINAPI *RequestEnableAsync)(Task *, Async **);
	HRESULT(WINAPI *Disable)(Task *);
	HRESULT(WINAPI *get_State)(Task *, int *); } *v; };

typedef struct Startup Startup; // IStartupTaskStatics
struct Startup { const struct { BASE(Startup) void *GetForCurrentPackageAsync; HRESULT(WINAPI *GetAsync)(Startup *, HSTRING, Async **); } *v; };

typedef struct Args Args; // IActivatedEventArgs
struct Args { const struct { BASE(Args) HRESULT(WINAPI *get_Kind)(Args *, int *); } *v; };

typedef struct Instance Instance; // IAppInstanceStatics
struct Instance { const struct { BASE(Instance) void *get_RecommendedInstance; HRESULT(WINAPI *GetActivatedEventArgs)(Instance *, Args **); } *v; };

static HRESULT factory(const WCHAR *name, REFIID iid, void **out) {
	HSTRING s;
	HRESULT hr = WindowsCreateString(name, lstrlenW(name), &s);
	if (FAILED(hr)) return hr;
	hr = RoGetActivationFactory(s, iid, out);
	WindowsDeleteString(s);
	return hr;
}

// finish waits for an operation, takes its result and releases it.
static HRESULT finish(Async *op, void *result) {
	Info *info;
	int status = 0; // started
	HRESULT hr = op->v->QueryInterface(op, &IID_Info, (void **)&info);
	if (SUCCEEDED(hr)) {
		for (int i = 0; i < 500 && SUCCEEDED(hr = info->v->get_Status(info, &status)) && status == 0; i++) Sleep(10);
		info->v->Release(info);
		if (SUCCEEDED(hr)) hr = status == 1 ? op->v->GetResults(op, result) : E_FAIL;
	}
	op->v->Release(op);
	return hr;
}

static int startup(int what) {
	Startup *st;
	Task *task = NULL;
	Async *op;
	HSTRING id;
	int state = -1;
	if (FAILED(factory(L"Windows.ApplicationModel.StartupTask", &IID_StartupStatics, (void **)&st))) return -1;
	// The same name as TaskId in assets/store/AppxManifest.xml.
	HRESULT hr = WindowsCreateString(L"Bunshare", 8, &id);
	if (SUCCEEDED(hr)) {
		hr = st->v->GetAsync(st, id, &op);
		if (SUCCEEDED(hr)) hr = finish(op, &task);
		WindowsDeleteString(id);
	}
	st->v->Release(st);
	if (FAILED(hr) || !task) return -1;
	if (what == storeEnable) {
		hr = task->v->RequestEnableAsync(task, &op);
		if (SUCCEEDED(hr)) hr = finish(op, &state);
	} else {
		if (what == storeDisable) hr = task->v->Disable(task);
		if (SUCCEEDED(hr)) hr = task->v->get_State(task, &state);
	}
	task->v->Release(task);
	return FAILED(hr) ? -1 : state;
}

static int at_signin(void) {
	Instance *in;
	Args *args = NULL;
	int kind = 0;
	if (FAILED(factory(L"Windows.ApplicationModel.AppInstance", &IID_InstanceStatics, (void **)&in))) return 0;
	if (SUCCEEDED(in->v->GetActivatedEventArgs(in, &args)) && args) {
		if (FAILED(args->v->get_Kind(args, &kind))) kind = 0;
		args->v->Release(args);
	}
	in->v->Release(in);
	return kind == 1020; // ActivationKind.StartupTask
}

typedef struct { int what, result; } Call;

static DWORD WINAPI worker(void *p) {
	Call *c = p;
	if (FAILED(RoInitialize(RO_INIT_MULTITHREADED))) return 0;
	c->result = c->what < 0 ? at_signin() : startup(c->what);
	RoUninitialize();
	return 0;
}

// Go moves between threads that may already be set up another way, so every
// call gets a fresh one.
static int run(int what, int otherwise) {
	Call c = {what, otherwise};
	HANDLE t = CreateThread(NULL, 0, worker, &c, 0, NULL);
	if (!t) return otherwise;
	WaitForSingleObject(t, INFINITE);
	CloseHandle(t);
	return c.result;
}

int store_startup(int what) { return run(what, -1); }
int store_at_signin(void) { return run(-1, 0); }
