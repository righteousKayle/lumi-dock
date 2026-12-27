// Wayland helper. The desktop portal owns selection and permission prompts.
// Feed a private Y4M pipe to the same packaged encoder as the X11 backend.
#include <gio/gio.h>
#include <gio/gunixfdlist.h>
#include <gst/gst.h>
#include <glib-unix.h>
#include <stdio.h>
#include <unistd.h>
#include <signal.h>
#include <sys/prctl.h>
#include <sys/wait.h>

#define BUS "org.freedesktop.portal.Desktop"
#define ROOT "/org/freedesktop/portal/desktop"
#define CAST "org.freedesktop.portal.ScreenCast"
static GDBusConnection *bus;
static GVariant *answer;
static char *request_path;
static GMainLoop *loop;

static void response(GDBusConnection *c, const char *sender, const char *path,
                     const char *iface, const char *signal, GVariant *args, void *ctx) {
    if (g_strcmp0(path, request_path)) return;
    guint status;
    g_variant_get(args, "(u@a{sv})", &status, &answer);
    if (status) { g_printerr("Screen selection declined\n"); exit(1); }
    g_main_loop_quit(loop);
}

static GVariant *request(const char *method, GVariant *args) {
    GError *error = NULL;
    g_autoptr(GVariant) result = g_dbus_connection_call_sync(bus,BUS,ROOT,CAST,method,
        args,G_VARIANT_TYPE("(o)"),0,5000,NULL,&error);
    if (!result) { g_printerr("%s\n",error->message); exit(1); }
    g_variant_get(result,"(o)",&request_path);
    g_main_loop_run(loop);
    g_clear_pointer(&request_path,g_free);
    return g_steal_pointer(&answer);
}

static int select_screen(guint *node) {
    GError *error = NULL;
    bus = g_bus_get_sync(G_BUS_TYPE_SESSION,NULL,&error);
    if (!bus) { g_printerr("%s\n",error->message); return -1; }
    loop = g_main_loop_new(NULL,FALSE);
    guint sub = g_dbus_connection_signal_subscribe(bus,BUS,"org.freedesktop.portal.Request",
            "Response",NULL,NULL,0,response,NULL,NULL);
    g_autofree char *token = g_strdup_printf("lumi_%u",g_random_int());
    GVariantBuilder create;
    g_variant_builder_init(&create,G_VARIANT_TYPE_VARDICT);
    g_variant_builder_add(&create,"{sv}","session_handle_token",g_variant_new_string(token));
    g_autoptr(GVariant) created = request("CreateSession",g_variant_new("(a{sv})",&create));
    const char *session;
    if (!g_variant_lookup(created,"session_handle","&s",&session)) return -1;
    GVariantBuilder options;
    g_variant_builder_init(&options,G_VARIANT_TYPE_VARDICT);
    g_variant_builder_add(&options,"{sv}","types",g_variant_new_uint32(1));
    g_variant_builder_add(&options,"{sv}","multiple",g_variant_new_boolean(FALSE));
    g_autoptr(GVariant) selected = request("SelectSources",
        g_variant_new("(oa{sv})",session,&options));
    g_autoptr(GVariant) started = request("Start",g_variant_new("(osa{sv})",session,"",NULL));
    g_dbus_connection_signal_unsubscribe(bus,sub);
    g_autoptr(GVariant) streams = g_variant_lookup_value(started,"streams",G_VARIANT_TYPE("a(ua{sv})"));
    if (!streams || g_variant_n_children(streams)!=1) return -1;
    g_variant_get_child(streams,0,"(u*)",node,&answer);
    g_variant_unref(answer);
    g_autoptr(GUnixFDList) fds = NULL;
    g_autoptr(GVariant) remote = g_dbus_connection_call_with_unix_fd_list_sync(bus,BUS,
        ROOT,CAST,"OpenPipeWireRemote",g_variant_new("(oa{sv})",session,NULL),
        G_VARIANT_TYPE("(h)"),0,5000,NULL,&fds,NULL,&error);
    if (!remote || !fds) return -1;
    gint32 handle;
    g_variant_get(remote,"(h)",&handle);
    return g_unix_fd_list_get(fds,handle,NULL);
}

static gboolean stopping;
static gboolean stop_input(int fd, GIOCondition condition, gpointer pipe) {
    stopping = TRUE;
    g_main_loop_quit(loop);
    return G_SOURCE_REMOVE;
}
static gboolean message(GstBus *bus, GstMessage *msg, gpointer pipe) {
    if (GST_MESSAGE_TYPE(msg)==GST_MESSAGE_ERROR) {
        GError *error = NULL;
        gst_message_parse_error(msg,&error,NULL);
        g_printerr("%s\n",error->message);
        g_main_loop_quit(loop);
    }
    if (GST_MESSAGE_TYPE(msg)==GST_MESSAGE_EOS) g_main_loop_quit(loop);
    return G_SOURCE_CONTINUE;
}
static void child_setup(gpointer data) { prctl(PR_SET_PDEATHSIG,SIGTERM); }
static void exited(GPid pid,gint status,gpointer data) {
    g_printerr("Encoder stopped early\n");
    g_main_loop_quit(loop);
}

int main(int argc,char **argv) {
    if (argc!=3) return 2;
    gboolean test = !g_strcmp0(argv[1],"test");
    if (!test && g_strcmp0(argv[1],"record")) return 2;
    guint node=0;
    int fd=test ? -1 : select_screen(&node);
    if (!test && fd<0) return 1;
    if (test) loop=g_main_loop_new(NULL,FALSE);
    gst_init(NULL,NULL);
    g_autofree char *source = test ? g_strdup("videotestsrc is-live=true") :
        g_strdup_printf("pipewiresrc fd=%d path=%u do-timestamp=true",fd,node);
    g_autofree char *description = g_strdup_printf("%s ! videoconvert ! videorate ! "
        "video/x-raw,format=I420,framerate=24/1 ! y4menc ! fdsink name=output sync=false",source);
    GError *error=NULL;
    GstElement *pipeline=gst_parse_launch(description,&error);
    if (!pipeline || error) { g_printerr("%s\n",error->message); return 1; }
    g_autofree char *exe=g_file_read_link("/proc/self/exe",NULL);
    g_autofree char *dir=g_path_get_dirname(exe);
    g_autofree char *program=g_build_filename(dir,"ffmpeg",NULL);
    char *args[]={program,"-v","error","-n","-f","yuv4mpegpipe","-i","pipe:0","-an",
        "-vf","scale='min(1920,iw)':-2","-c:v","libx264","-preset","veryfast","-tune",
        "zerolatency","-crf","19","-g","48","-movflags","+frag_keyframe+delay_moov+default_base_moof",
        "-stats_period","0.15","-progress","pipe:1",argv[2],NULL};
    int input;
    GPid pid;
    if (!g_spawn_async_with_pipes(NULL,args,NULL,G_SPAWN_DO_NOT_REAP_CHILD,child_setup,
            NULL,&pid,&input,NULL,NULL,&error)) { g_printerr("%s\n",error->message); return 1; }
    signal(SIGPIPE,SIG_IGN);
    GstElement *sink=gst_bin_get_by_name(GST_BIN(pipeline),"output");
    g_object_set(sink,"fd",input,NULL);
    gst_bus_add_watch(gst_element_get_bus(pipeline),message,pipeline);
    guint watch=g_child_watch_add(pid,exited,NULL);
    g_unix_fd_add(0,G_IO_IN|G_IO_HUP|G_IO_ERR,stop_input,pipeline);
    if (gst_element_set_state(pipeline,GST_STATE_PLAYING)!=GST_STATE_CHANGE_FAILURE)
        g_main_loop_run(loop);
    gst_element_set_state(pipeline,GST_STATE_NULL);
    close(input);
    if (!stopping) return 1;
    g_source_remove(watch);
    int status;
    return waitpid(pid,&status,0)==pid && WIFEXITED(status) && WEXITSTATUS(status)==0 ? 0 : 1;
}
