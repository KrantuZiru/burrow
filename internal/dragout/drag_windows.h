#include <stdint.h>
#include <windows.h>

// new_object makes an IDataObject for a Go handle, and always releases that
// handle in the end. The object lives in the multithreaded apartment, so that
// other programs' calls to it never run on the window's thread. *ticket is for
// take_object.
HRESULT new_object(uintptr_t h, IStream **ticket);
HRESULT take_object(IStream *ticket, IDataObject **out);

// run_drag must be called on the thread that owns the window. *dropped is set
// if something took the files.
HRESULT run_drag(uintptr_t window, IDataObject *obj, int *dropped);
HRESULT enter_window_thread(void);
void release_object(IDataObject *obj);

// For the test.
HRESULT test_drop(IDataObject *obj, const wchar_t *folder, int *dropped);
HRESULT test_export(IDataObject *obj, void *buf, ULONG max, ULONG *n);
HRESULT test_import(const void *buf, ULONG n, IDataObject **out);
int is_busy(IDataObject *obj);
int test_pump(int cancel);
