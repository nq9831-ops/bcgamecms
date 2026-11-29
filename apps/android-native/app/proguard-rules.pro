# kotlinx.serialization ships its own consumer rules for @Serializable models.
# Keep request/response field names stable in optimized builds.
-keepattributes Signature, InnerClasses, EnclosingMethod
-keepattributes RuntimeVisibleAnnotations, RuntimeVisibleParameterAnnotations
