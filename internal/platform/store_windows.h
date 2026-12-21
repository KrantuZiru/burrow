// States of a Windows startup task, or -1 if Windows wouldn't answer.
enum { storeQuery, storeEnable, storeDisable };
int store_startup(int what);
// 1 if Windows started this app at sign-in, otherwise 0.
int store_at_signin(void);
