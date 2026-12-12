// What Explorer does when something is dropped, for the test. It runs in a second
// process, as Explorer does.
#define COBJMACROS
#define INITGUID
#include "drag_windows.h"
#include <ole2.h>
#include <shlobj.h>
#include <shobjidl.h>

static const GUID bhid_ui = {0x3981e225, 0xf559, 0x11d3, {0x8e, 0x3a, 0x00, 0xc0, 0x4f, 0x68, 0x37, 0xd5}}; // BHID_SFUIObject

// test_export writes down how another process can reach obj, test_import uses it.
HRESULT test_export(IDataObject *obj, void *buf, ULONG max, ULONG *n) {
	IStream *s;
	LARGE_INTEGER zero = {0};
	HRESULT hr = CreateStreamOnHGlobal(NULL, TRUE, &s);
	if (FAILED(hr)) return hr;
	hr = CoMarshalInterface(s, &IID_IDataObject, (IUnknown *)obj, MSHCTX_LOCAL, NULL, MSHLFLAGS_NORMAL);
	if (SUCCEEDED(hr)) hr = IStream_Seek(s, zero, STREAM_SEEK_SET, NULL);
	if (SUCCEEDED(hr)) hr = IStream_Read(s, buf, max, n);
	IStream_Release(s);
	return hr;
}
HRESULT test_import(const void *buf, ULONG n, IDataObject **out) {
	IStream *s;
	LARGE_INTEGER zero = {0};
	HRESULT hr = CreateStreamOnHGlobal(NULL, TRUE, &s);
	if (FAILED(hr)) return hr;
	hr = IStream_Write(s, buf, n, NULL);
	if (SUCCEEDED(hr)) hr = IStream_Seek(s, zero, STREAM_SEEK_SET, NULL);
	if (SUCCEEDED(hr)) hr = CoUnmarshalInterface(s, &IID_IDataObject, (void **)out);
	IStream_Release(s);
	return hr;
}
HRESULT test_drop(IDataObject *obj, const wchar_t *folder, int *dropped) {
	IShellItem *item = NULL;
	IDropTarget *target = NULL;
	DWORD effect = DROPEFFECT_COPY;
	POINTL at = {0, 0};
	HRESULT hr = SHCreateItemFromParsingName(folder, NULL, &IID_IShellItem, (void **)&item);
	if (SUCCEEDED(hr)) hr = IShellItem_BindToHandler(item, NULL, &bhid_ui, &IID_IDropTarget, (void **)&target);
	if (SUCCEEDED(hr)) hr = IDropTarget_DragEnter(target, obj, MK_LBUTTON, at, &effect);
	if (SUCCEEDED(hr) && effect != DROPEFFECT_COPY) hr = E_UNEXPECTED; // it wouldn't take them
	effect = DROPEFFECT_COPY;
	if (SUCCEEDED(hr)) hr = IDropTarget_Drop(target, obj, 0, at, &effect);
	*dropped = is_busy(obj) ? 2 : effect != DROPEFFECT_NONE;
	if (target) IDropTarget_Release(target);
	if (item) IShellItem_Release(item);
	return hr;
}

// test_pump also answers any question Windows asks, such as "try again?", with
// Cancel.
static BOOL CALLBACK cancel_dialog(HWND w, LPARAM count) {
	DWORD pid;
	wchar_t class[32] = L"";
	GetWindowThreadProcessId(w, &pid);
	GetClassNameW(w, class, 32);
	if (pid == GetCurrentProcessId() && IsWindowVisible(w) && (!wcscmp(class, L"#32770") || !wcscmp(class, L"OperationStatusWindow"))) {
		PostMessageW(w, WM_CLOSE, 0, 0);
		++*(int *)count;
	}
	return TRUE;
}
int test_pump(int cancel) {
	MSG m;
	int n = 0;
	if (cancel) EnumWindows(cancel_dialog, (LPARAM)&n);
	while (PeekMessageW(&m, NULL, 0, 0, PM_REMOVE)) {
		TranslateMessage(&m);
		DispatchMessageW(&m);
	}
	return n;
}
