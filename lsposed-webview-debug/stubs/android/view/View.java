package android.view;

import android.content.res.Resources;

public class View {
    public static final int VISIBLE = 0;
    public static final int INVISIBLE = 4;
    public static final int GONE = 8;
    public static final int NO_ID = -1;

    public int getId() { return NO_ID; }
    public Resources getResources() { return null; }
    public void setVisibility(int visibility) {}
}
